// SPDX-License-Identifier: GPL-3.0-only

// Package state manages platform ownership lifecycle (one-time UNCLAIMED -> OWNED
// setup lock that never re-opens on empty/corrupted user tables), opt-in metadata
// services (all off by default), stations, mounts, HLS streams, and autonomous
// engine snapshot generation.
package state

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/db"
	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
	"github.com/anne-skydancer/shostakovich/control/internal/podcast"
	"github.com/anne-skydancer/shostakovich/control/internal/sftpd"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
	"golang.org/x/crypto/ssh"

	"github.com/anne-skydancer/shostakovich/control/internal/fsutil"
)

var (
	ErrAlreadyClaimed   = errors.New("state: platform is already claimed; setup is permanently disabled")
	ErrSetupLocked      = errors.New("state: OWNED.lock present; refusing to re-arm setup on missing/damaged state")
	ErrInvalidClaimCode = errors.New("state: invalid one-time setup claim secret")
	ErrInvalidSlug      = errors.New("state: station slug must match ^[a-z0-9][a-z0-9-]{0,47}$")
	ErrDuplicateStation = errors.New("state: station slug already exists")
	ErrStationNotFound  = errors.New("state: station not found")
	ErrUserNotFound     = errors.New("state: user not found")
	ErrSFTPDisabled     = errors.New("state: SFTP file operations are disabled for this user account")
	ErrAuthFailed       = errors.New("state: invalid credentials")
)

var validSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

type LifecycleState string

const (
	LifecycleUnclaimed LifecycleState = "UNCLAIMED"
	LifecycleOwned     LifecycleState = "OWNED"
)

type User struct {
	ID                  int64     `json:"id"`
	Email               string    `json:"email"`
	DisplayName         string    `json:"display_name"`
	PasswordHash        string    `json:"password_hash,omitempty"`
	PasswordSaltHex     string    `json:"password_salt_hex,omitempty"`
	IsPlatformAdmin     bool      `json:"is_platform_admin"`
	IsDisabled          bool      `json:"is_disabled"`
	CanUseSFTP          bool      `json:"can_use_sftp"`
	SSHAuthorizedKeys   []string  `json:"ssh_authorized_keys,omitempty"`
	AllowedStationSlugs []string  `json:"allowed_station_slugs,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// PublicUser strips password hashes/salts for safe REST API responses.
type PublicUser struct {
	ID                  int64     `json:"id"`
	Email               string    `json:"email"`
	DisplayName         string    `json:"display_name"`
	IsPlatformAdmin     bool      `json:"is_platform_admin"`
	IsDisabled          bool      `json:"is_disabled"`
	CanUseSFTP          bool      `json:"can_use_sftp"`
	SSHKeyCount         int       `json:"ssh_key_count"`
	AllowedStationSlugs []string  `json:"allowed_station_slugs,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

type MetadataServiceConfig struct {
	ServiceKey         string `json:"service_key"` // "musicbrainz", "gnudb", "lastfm"
	Enabled            bool   `json:"enabled"`     // Always false by default
	EndpointURL        string `json:"endpoint_url"`
	ContactUserAgent   string `json:"contact_user_agent,omitempty"`
	HasEncryptedAPIKey bool   `json:"has_encrypted_api_key"`
	apiKeyCipherHex    string
}

type MountConfig struct {
	MountPath    string `json:"mount_path"`            // e.g. "/radio.mp3"
	DisplayName  string `json:"display_name"`          // e.g. "192 kbps MP3"
	Format       string `json:"format"`                // "mp3", "ogg_vorbis", "aac_lc"
	MP3Encoder   string `json:"mp3_encoder,omitempty"` // "rusty_mp3" (fast/general) or "mp3lame_rs" (classical/reference)
	BitrateKbps  uint16 `json:"bitrate_kbps"`
	IsDefault    bool   `json:"is_default"`
	IsPublic     bool   `json:"is_public"`
	EnableAutoDJ bool   `json:"enable_autodj"`
}

type HLSVariantConfig struct {
	Name        string `json:"name"`
	BitrateKbps uint16 `json:"bitrate_kbps"`
}

// DJAccount authorizes a live streamer over Icecast SOURCE or HTTP PUT.
type DJAccount struct {
	Username    string `json:"username"`
	Password    string `json:"password,omitempty"`
	DisplayName string `json:"display_name"`
}

// LuaHookConfig stores one of the 6 ordered Lua 5.4 station hook slots.
type LuaHookConfig struct {
	Slot         string `json:"slot"` // "top", "pre_playlists", "pre_live", "pre_crossfade", "main", "bottom"
	IsEnabled    bool   `json:"is_enabled"`
	ScriptSource string `json:"script_source"`
}

// MediaAnalysisEntry caches offline ITU-R BS.1770-4 track/album loudness, true-peak,
// DRM flag, and 2-play digital-clipping quarantine counters per relative track path.
type MediaAnalysisEntry struct {
	RelativePath        string   `json:"relative_path"`
	IntegratedLUFS      *float32 `json:"integrated_lufs,omitempty"`
	AlbumIntegratedLUFS *float32 `json:"album_integrated_lufs,omitempty"`
	TruePeakDBFS        float32  `json:"true_peak_dbfs"`
	DurationFrames48k   uint64   `json:"duration_frames_48k"`
	IsClipped           bool     `json:"is_clipped"`
	IsEncrypted         bool     `json:"is_encrypted"`
	ClippedPlayCount    uint16   `json:"clipped_play_count"`
	CueInFrames48k      *uint64  `json:"cue_in_frames_48k,omitempty"`
	CueOutFrames48k     *uint64  `json:"cue_out_frames_48k,omitempty"`
	CrossfadeMs         *uint32  `json:"crossfade_ms,omitempty"`
	OverrideTitle       string   `json:"override_title,omitempty"`
	OverrideArtist      string   `json:"override_artist,omitempty"`
	OverrideAlbum       string   `json:"override_album,omitempty"`
	OverrideComposer    string   `json:"override_composer,omitempty"`
	OverrideDiscNumber  *uint16  `json:"override_disc_number,omitempty"`
	OverrideTrackNumber *uint32  `json:"override_track_number,omitempty"`
}

type QueuedTrack struct {
	MediaID          uint64   `json:"media_id"`
	FilePath         string   `json:"file_path"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Album            string   `json:"album"`
	TrackLUFS        *float32 `json:"track_lufs"`
	AlbumLUFS        *float32 `json:"album_lufs"`
	IsEncrypted      bool     `json:"is_encrypted"`
	IsClipped        bool     `json:"is_clipped"`
	ClippedPlayCount uint16   `json:"clipped_play_count"`
}

// EngineSnapshot matches Rust's shostakovich_ipc::StationSnapshot wire JSON schema.
type EngineSnapshot struct {
	StationSlug           string                 `json:"station_slug"`
	StationName           string                 `json:"station_name"`
	StationDescription    string                 `json:"station_description"`
	StationGenre          string                 `json:"station_genre"`
	PublicHost            string                 `json:"public_host"`
	IcecastLoopbackPort   uint16                 `json:"icecast_loopback_port"`
	DJLoopbackPort        uint16                 `json:"dj_loopback_port"`
	IcecastSourceUser     string                 `json:"icecast_source_user"`
	IcecastSourcePassword string                 `json:"icecast_source_password"`
	DSPPreset             string                 `json:"dsp_preset"`
	TargetLUFS            float32                `json:"target_lufs"`
	ShareEncoders         bool                   `json:"share_encoders"`
	DJAccounts            []DJAccount            `json:"dj_accounts"`
	DJCrossfadeMs         uint32                 `json:"dj_crossfade_ms"`
	DJReconnectGraceMs    uint32                 `json:"dj_reconnect_grace_ms"`
	RecordLiveDJ          bool                   `json:"record_live_dj"`
	RecordingsDir         string                 `json:"recordings_dir"`
	LuaHooks              []LuaHookConfig        `json:"lua_hooks"`
	Mounts                []MountConfig          `json:"mounts"`
	EnableHLS             bool                   `json:"enable_hls"`
	HLSSegmentLengthSec   uint16                 `json:"hls_segment_length_sec"`
	HLSSegmentsInPlaylist uint16                 `json:"hls_segments_in_playlist"`
	HLSSegmentsOverhead   uint16                 `json:"hls_segments_overhead"`
	HLSVariants           []HLSVariantConfig     `json:"hls_variants"`
	Units                 []playlist.PlannedUnit `json:"units"`
	Queue                 []QueuedTrack          `json:"queue"`
}

type Station struct {
	ID                    int64                         `json:"id"`
	Slug                  string                        `json:"slug"`
	Name                  string                        `json:"name"`
	Description           string                        `json:"description"`
	Genre                 string                        `json:"genre"`
	Timezone              string                        `json:"timezone"`
	MediaDir              string                        `json:"media_dir"`
	RecordingsDir         string                        `json:"recordings_dir"`
	PodcastsDir           string                        `json:"podcasts_dir"`
	IcecastLoopbackPort   uint16                        `json:"icecast_loopback_port"`
	DJLoopbackPort        uint16                        `json:"dj_loopback_port"`
	IcecastSourcePassword string                        `json:"-"`
	IcecastAdminPassword  string                        `json:"-"`
	DSPPreset             string                        `json:"dsp_preset"`
	ShareEncoders         bool                          `json:"share_encoders"`
	RecordLiveDJ          bool                          `json:"record_live_dj"`
	DJCrossfadeMs         uint32                        `json:"dj_crossfade_ms"`
	DJReconnectGraceMs    uint32                        `json:"dj_reconnect_grace_ms"`
	DJAccounts            []DJAccount                   `json:"-"`
	LuaHooks              []LuaHookConfig               `json:"lua_hooks,omitempty"`
	MediaAnalysis         map[string]MediaAnalysisEntry `json:"media_analysis,omitempty"`
	EnableHLS             bool                          `json:"enable_hls"`
	HLSSegmentLengthSec   uint16                        `json:"hls_segment_length_sec"`
	HLSSegmentsInPlaylist uint16                        `json:"hls_segments_in_playlist"`
	HLSSegmentsOverhead   uint16                        `json:"hls_segments_overhead"`
	Mounts                []MountConfig                 `json:"mounts"`
	HLSVariants           []HLSVariantConfig            `json:"hls_variants"`
	Playlists             []playlist.Playlist           `json:"playlists"`
	PodcastConfig         podcast.Config                `json:"podcast_config"`
	PodcastEpisodes       []podcast.Episode             `json:"podcast_episodes,omitempty"`
	PlayHistory           []playlist.PlayHistoryEntry   `json:"play_history,omitempty"`
	CreatedAt             time.Time                     `json:"created_at"`
}

// PersistedStation carries Icecast and DJ secrets on disk (mode 0600) while keeping them redacted from API responses.
type persistedStation struct {
	Station
	SourcePassword string      `json:"source_password"`
	AdminPassword  string      `json:"admin_password"`
	DJSecrets      []DJAccount `json:"dj_secrets,omitempty"`
}

type persistedLocation struct {
	storage.StorageLocation
	RemoteSecrets *storage.RemoteConfig `json:"remote_secrets,omitempty"`
}

type persistedData struct {
	Lifecycle          LifecycleState                   `json:"lifecycle"`
	ClaimedAt          *time.Time                       `json:"claimed_at,omitempty"`
	PublicHost         string                           `json:"public_host"`
	JailOrChrootName   string                           `json:"jail_or_chroot_name"`
	Users              []User                           `json:"users"`
	RecoveryCodeHashes []string                         `json:"recovery_code_hashes"`
	MetadataServices   map[string]MetadataServiceConfig `json:"metadata_services"`
	StorageLocations   []persistedLocation              `json:"storage_locations,omitempty"`
	Stations           []persistedStation               `json:"stations"`
}

type Store struct {
	mu         sync.RWMutex
	dataDir    string
	claimToken string
	pgConn     *sql.DB
	data       persistedData
}

// Open loads existing platform state from dataDir or initializes an UNCLAIMED instance.
// If OWNED.lock exists on disk while state is missing or UNCLAIMED, Open fails closed
// so database loss can never re-open initial setup.
func Open(dataDir string, defaultPublicHost string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("mkdir data dir: %w", err)
	}
	stateFile := filepath.Join(dataDir, "platform_state.json")
	lockFile := filepath.Join(dataDir, "OWNED.lock")
	tokenFile := filepath.Join(dataDir, "claim.token")

	_, lockExistsErr := os.Stat(lockFile)
	lockExists := lockExistsErr == nil

	s := &Store{dataDir: dataDir}
	raw, readErr := os.ReadFile(stateFile)
	if readErr == nil {
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("corrupt platform_state.json: %w", err)
		}
		for i := range s.data.Stations {
			s.data.Stations[i].Station.IcecastSourcePassword = s.data.Stations[i].SourcePassword
			s.data.Stations[i].Station.IcecastAdminPassword = s.data.Stations[i].AdminPassword
			s.data.Stations[i].Station.DJAccounts = s.data.Stations[i].DJSecrets
			if s.data.Stations[i].Station.PodcastsDir == "" {
				s.data.Stations[i].Station.PodcastsDir = filepath.Join(s.dataDir, "locations", "default-podcasts", s.data.Stations[i].Station.Slug)
			}
		}
		for i := range s.data.StorageLocations {
			s.data.StorageLocations[i].StorageLocation.Remote = s.data.StorageLocations[i].RemoteSecrets
			s.data.StorageLocations[i].StorageLocation.HasRemoteSecrets = s.data.StorageLocations[i].RemoteSecrets != nil
		}
		s.ensureDefaultLocationsLocked()
		if lockExists && s.data.Lifecycle != LifecycleOwned {
			return nil, ErrSetupLocked
		}
		if s.data.Lifecycle == LifecycleUnclaimed {
			tok, err := loadOrCreateClaimToken(tokenFile)
			if err != nil {
				return nil, err
			}
			s.claimToken = tok
		}
		return s, nil
	}

	if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	if lockExists {
		// Fail closed: OWNED.lock exists without platform_state.json -> never re-open setup!
		return nil, ErrSetupLocked
	}

	if defaultPublicHost == "" {
		defaultPublicHost = "localhost"
	}
	s.data = persistedData{
		Lifecycle:        LifecycleUnclaimed,
		PublicHost:       defaultPublicHost,
		JailOrChrootName: "streaming-server",
		MetadataServices: map[string]MetadataServiceConfig{
			"musicbrainz": {ServiceKey: "musicbrainz", Enabled: false, EndpointURL: "https://musicbrainz.org/ws/2"},
			"gnudb":       {ServiceKey: "gnudb", Enabled: false, EndpointURL: "https://gnudb.gnudb.org/~cddb/cddb.cgi"},
			"lastfm":      {ServiceKey: "lastfm", Enabled: false, EndpointURL: "https://ws.audioscrobbler.com/2.0/"},
		},
	}
	tok, err := loadOrCreateClaimToken(tokenFile)
	if err != nil {
		return nil, err
	}
	s.claimToken = tok
	s.ensureDefaultLocationsLocked()
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// AttachPostgres binds an active PostgreSQL connection to Store:
//   - If PostgreSQL already holds an OWNED lock while local state is UNCLAIMED,
//     AttachPostgres fails closed (ErrSetupLocked) so wiping disk can never re-open setup.
//   - If PostgreSQL holds a newer/populated platform document, restores it; otherwise
//     mirrors current state into PostgreSQL and keeps both synchronized on every save.
func (s *Store) AttachPostgres(ctx context.Context, conn *sql.DB) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, pgOwned, err := db.LoadPlatformDocument(ctx, conn)
	if err != nil {
		return err
	}
	if pgOwned && s.data.Lifecycle != LifecycleOwned && len(raw) == 0 {
		return ErrSetupLocked
	}
	if len(raw) > 0 && s.data.Lifecycle == LifecycleUnclaimed {
		var loaded persistedData
		if err := json.Unmarshal(raw, &loaded); err == nil && loaded.Lifecycle == LifecycleOwned {
			s.data = loaded
			for i := range s.data.Stations {
				s.data.Stations[i].Station.IcecastSourcePassword = s.data.Stations[i].SourcePassword
				s.data.Stations[i].Station.IcecastAdminPassword = s.data.Stations[i].AdminPassword
				s.data.Stations[i].Station.DJAccounts = s.data.Stations[i].DJSecrets
			}
			for i := range s.data.StorageLocations {
				s.data.StorageLocations[i].StorageLocation.Remote = s.data.StorageLocations[i].RemoteSecrets
				s.data.StorageLocations[i].StorageLocation.HasRemoteSecrets = s.data.StorageLocations[i].RemoteSecrets != nil
			}
			s.claimToken = ""
			_ = os.Remove(filepath.Join(s.dataDir, "claim.token"))
			_ = os.WriteFile(filepath.Join(s.dataDir, "OWNED.lock"), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o440)
		}
	}
	s.pgConn = conn
	return s.saveLocked()
}

func (s *Store) ensureDefaultLocationsLocked() {
	if len(s.data.StorageLocations) > 0 {
		return
	}
	ctx := context.Background()
	defaults := []struct {
		name    string
		purpose storage.Purpose
	}{
		{"default-media", storage.PurposeMedia},
		{"default-recordings", storage.PurposeRecordings},
		{"default-podcasts", storage.PurposePodcasts},
		{"default-backups", storage.PurposeBackups},
	}
	for i, d := range defaults {
		loc := storage.StorageLocation{
			ID:        int64(i + 1),
			Name:      d.name,
			Purpose:   d.purpose,
			Backend:   storage.BackendInJail,
			Access:    storage.AccessManaged,
			LocalPath: filepath.Join(s.dataDir, "locations", d.name),
			CreatedAt: time.Now().UTC(),
		}
		_ = storage.InitializeLocation(ctx, &loc)
		s.data.StorageLocations = append(s.data.StorageLocations, persistedLocation{StorageLocation: loc})
	}
}

// CreateStorageLocation initializes, verifies (including mount-sentinel or remote connectivity),
// and persists a named StorageLocation.
func (s *Store) CreateStorageLocation(ctx context.Context, loc storage.StorageLocation) (*storage.StorageLocation, error) {
	loc.Name = strings.TrimSpace(loc.Name)
	if loc.Name == "" {
		return nil, errors.New("state: storage location name is required")
	}
	if loc.Purpose == "" {
		loc.Purpose = storage.PurposeMedia
	}
	if loc.Backend == "" {
		loc.Backend = storage.BackendInJail
	}
	if loc.LocalPath == "" {
		loc.LocalPath = filepath.Join(s.dataDir, "locations", loc.Name)
	}
	if err := storage.InitializeLocation(ctx, &loc); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var maxID int64
	for _, existing := range s.data.StorageLocations {
		if strings.EqualFold(existing.Name, loc.Name) {
			return nil, fmt.Errorf("state: storage location %q already exists", loc.Name)
		}
		if existing.ID > maxID {
			maxID = existing.ID
		}
	}
	loc.ID = maxID + 1
	loc.HasRemoteSecrets = loc.Remote != nil
	if loc.CreatedAt.IsZero() {
		loc.CreatedAt = time.Now().UTC()
	}

	s.data.StorageLocations = append(s.data.StorageLocations, persistedLocation{
		StorageLocation: loc,
		RemoteSecrets:   loc.Remote,
	})
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := loc
	return &out, nil
}

func (s *Store) ListStorageLocations() []storage.StorageLocation {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]storage.StorageLocation, len(s.data.StorageLocations))
	for i, pl := range s.data.StorageLocations {
		out[i] = pl.StorageLocation
	}
	return out
}

// VerifyAllStorageLocations checks mount sentinels and remote reachability across all
// registered StorageLocations, marking unmounted ZFS/bind locations UNAVAILABLE without
// deleting any catalog or playlist state.
func (s *Store) VerifyAllStorageLocations(ctx context.Context) []storage.StorageLocation {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]storage.StorageLocation, len(s.data.StorageLocations))
	for i := range s.data.StorageLocations {
		_ = storage.VerifyLocation(ctx, &s.data.StorageLocations[i].StorageLocation)
		out[i] = s.data.StorageLocations[i].StorageLocation
	}
	_ = s.saveLocked()
	return out
}

func (s *Store) IsUnclaimed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Lifecycle == LifecycleUnclaimed
}

func (s *Store) PublicHost() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.PublicHost
}

// ClaimTokenPath returns the host-admin-readable one-time claim secret file path.
func (s *Store) ClaimTokenPath() string {
	return filepath.Join(s.dataDir, "claim.token")
}

// ClaimInitialOwner creates the first platform administrator, permanently locks
// LifecycleState to OWNED, writes OWNED.lock, deletes claim.token, and returns 8
// one-time offline recovery codes. If skipTokenCheckForCLI is true (used only by
// the root in-jail `shostakovich setup` CLI), claimToken is not required.
func (s *Store) ClaimInitialOwner(
	claimToken string,
	skipTokenCheckForCLI bool,
	email string,
	displayName string,
	password string,
	publicHost string,
) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.data.Lifecycle != LifecycleUnclaimed {
		return nil, ErrAlreadyClaimed
	}
	if !skipTokenCheckForCLI {
		if s.claimToken == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(claimToken)), []byte(s.claimToken)) != 1 {
			return nil, ErrInvalidClaimCode
		}
	}
	if strings.TrimSpace(email) == "" || len(password) < 10 {
		return nil, errors.New("state: email required and password must be at least 10 characters")
	}
	if strings.TrimSpace(publicHost) != "" {
		if err := ValidatePublicHost(publicHost); err != nil {
			return nil, err
		}
	}

	saltHex, hashHex, err := hashPassword(password)
	if err != nil {
		return nil, err
	}

	recoveryPlain := make([]string, 8)
	recoveryHashes := make([]string, 8)
	for i := 0; i < 8; i++ {
		code, err := randomHex(8) // 16 hex chars per recovery code
		if err != nil {
			return nil, err
		}
		recoveryPlain[i] = code
		sum := sha256.Sum256([]byte(code))
		recoveryHashes[i] = hex.EncodeToString(sum[:])
	}

	now := time.Now().UTC()
	if strings.TrimSpace(publicHost) != "" {
		s.data.PublicHost = strings.TrimSpace(publicHost)
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = "Platform Owner"
	}

	s.data.Users = append(s.data.Users, User{
		ID:              1,
		Email:           strings.TrimSpace(email),
		DisplayName:     strings.TrimSpace(displayName),
		PasswordHash:    hashHex,
		PasswordSaltHex: saltHex,
		IsPlatformAdmin: true,
		CreatedAt:       now,
	})
	s.data.RecoveryCodeHashes = recoveryHashes
	s.data.Lifecycle = LifecycleOwned
	s.data.ClaimedAt = &now
	s.claimToken = ""

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(s.dataDir, "OWNED.lock")
	if err := os.WriteFile(lockPath, []byte(now.Format(time.RFC3339)+"\n"), 0o440); err != nil {
		return nil, fmt.Errorf("write OWNED.lock: %w", err)
	}
	_ = os.Remove(filepath.Join(s.dataDir, "claim.token"))
	return recoveryPlain, nil
}

// Authenticate verifies an active user's email and password in constant time.
func (s *Store) Authenticate(email, password string) (*User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, u := range s.data.Users {
		if strings.EqualFold(u.Email, strings.TrimSpace(email)) {
			if u.IsDisabled {
				return nil, ErrAuthFailed
			}
			computed := derivePasswordHex(password, u.PasswordSaltHex)
			if subtle.ConstantTimeCompare([]byte(computed), []byte(u.PasswordHash)) == 1 {
				copyUser := u
				return &copyUser, nil
			}
			return nil, ErrAuthFailed
		}
	}
	return nil, ErrAuthFailed
}

// CreateUser registers a secondary platform admin or station-scoped user.
// By default `canUseSFTP` is explicit opt-in (`false` unless toggled on).
func (s *Store) CreateUser(email, displayName, password string, isPlatformAdmin, canUseSFTP bool, allowedStations []string) (*PublicUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanEmail := strings.TrimSpace(email)
	if cleanEmail == "" || len(password) < 10 {
		return nil, errors.New("state: email required and password must be at least 10 characters")
	}
	var maxID int64
	for _, existing := range s.data.Users {
		if strings.EqualFold(existing.Email, cleanEmail) {
			return nil, errors.New("state: user email already exists")
		}
		if existing.ID > maxID {
			maxID = existing.ID
		}
	}
	saltHex, hashHex, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	disp := strings.TrimSpace(displayName)
	if disp == "" {
		disp = cleanEmail
	}
	u := User{
		ID:                  maxID + 1,
		Email:               cleanEmail,
		DisplayName:         disp,
		PasswordHash:        hashHex,
		PasswordSaltHex:     saltHex,
		IsPlatformAdmin:     isPlatformAdmin,
		CanUseSFTP:          canUseSFTP,
		AllowedStationSlugs: allowedStations,
		CreatedAt:           time.Now().UTC(),
	}
	s.data.Users = append(s.data.Users, u)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	pu := toPublicUser(u)
	return &pu, nil
}

// ListUsers returns all users with password hashes redacted.
func (s *Store) ListUsers() []PublicUser {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]PublicUser, len(s.data.Users))
	for i, u := range s.data.Users {
		out[i] = toPublicUser(u)
	}
	return out
}

// SetUserSFTPAccess toggles whether a user account is permitted to perform bulk
// file operations via SFTP (using their normal Shostakovich account, no separate SFTP user)
// and optionally attaches an SSH public key (`ssh-ed25519 ...` / `ssh-rsa ...`).
func (s *Store) SetUserSFTPAccess(email string, canUseSFTP bool, addSSHAuthorizedKey string) (*PublicUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanEmail := strings.TrimSpace(email)
	for i := range s.data.Users {
		if strings.EqualFold(s.data.Users[i].Email, cleanEmail) {
			s.data.Users[i].CanUseSFTP = canUseSFTP
			if trimmedKey := strings.TrimSpace(addSSHAuthorizedKey); trimmedKey != "" {
				if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmedKey)); err != nil {
					return nil, fmt.Errorf("state: invalid SSH public key: %w", err)
				}
				already := false
				for _, existing := range s.data.Users[i].SSHAuthorizedKeys {
					if strings.TrimSpace(existing) == trimmedKey {
						already = true
						break
					}
				}
				if !already {
					s.data.Users[i].SSHAuthorizedKeys = append(s.data.Users[i].SSHAuthorizedKeys, trimmedKey)
				}
			}
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
			pu := toPublicUser(s.data.Users[i])
			return &pu, nil
		}
	}
	return nil, ErrUserNotFound
}

// AuthenticateSFTPPassword verifies a user's normal Shostakovich credentials for SFTP,
// strictly enforces their per-user `CanUseSFTP` toggle, and constructs their multi-station
// virtual root (`/<station_slug>/...`) scoped to their permitted stations.
func (s *Store) AuthenticateSFTPPassword(loginUser, password string) (*sftpd.SessionGrant, error) {
	pinnedSlug, email := sftpd.SplitOptionalStationLogin(loginUser)
	u, err := s.Authenticate(email, password)
	if err != nil {
		return nil, err
	}
	if !u.CanUseSFTP {
		return nil, ErrSFTPDisabled
	}
	return s.buildSFTPSessionGrant(*u, pinnedSlug)
}

// AuthenticateSFTPPublicKey verifies an SSH public key attached to a user's Shostakovich
// profile, strictly enforces their per-user `CanUseSFTP` toggle, and constructs their grant.
func (s *Store) AuthenticateSFTPPublicKey(loginUser string, pubKey ssh.PublicKey) (*sftpd.SessionGrant, error) {
	pinnedSlug, email := sftpd.SplitOptionalStationLogin(loginUser)

	s.mu.RLock()
	var matched *User
	for i := range s.data.Users {
		u := &s.data.Users[i]
		if !strings.EqualFold(u.Email, email) || u.IsDisabled {
			continue
		}
		for _, authLine := range u.SSHAuthorizedKeys {
			if sftpd.PublicKeysEqual(pubKey, authLine) {
				cp := u.Clone()
				matched = &cp
				break
			}
		}
	}
	s.mu.RUnlock()

	if matched == nil {
		return nil, ErrAuthFailed
	}
	if !matched.CanUseSFTP {
		return nil, ErrSFTPDisabled
	}
	return s.buildSFTPSessionGrant(*matched, pinnedSlug)
}

func (s *Store) buildSFTPSessionGrant(u User, pinnedSlug string) (*sftpd.SessionGrant, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	allowedSet := make(map[string]bool, len(u.AllowedStationSlugs))
	for _, sl := range u.AllowedStationSlugs {
		allowedSet[strings.ToLower(strings.TrimSpace(sl))] = true
	}

	mounts := make(map[string]sftpd.StationMount)
	for _, ps := range s.data.Stations {
		if !u.IsPlatformAdmin && !allowedSet[ps.Slug] {
			continue
		}
		mounts[ps.Slug] = sftpd.StationMount{
			StationSlug: ps.Slug,
			RootDir:     ps.MediaDir,
			ReadOnly:    false,
		}
	}
	if pinnedSlug != "" {
		if _, ok := mounts[pinnedSlug]; !ok {
			return nil, ErrStationNotFound
		}
	}
	return &sftpd.SessionGrant{
		Email:         u.Email,
		PinnedStation: pinnedSlug,
		Mounts:        mounts,
	}, nil
}

func toPublicUser(u User) PublicUser {
	return PublicUser{
		ID:                  u.ID,
		Email:               u.Email,
		DisplayName:         u.DisplayName,
		IsPlatformAdmin:     u.IsPlatformAdmin,
		IsDisabled:          u.IsDisabled,
		CanUseSFTP:          u.CanUseSFTP,
		SSHKeyCount:         len(u.SSHAuthorizedKeys),
		AllowedStationSlugs: slices.Clone(u.AllowedStationSlugs),
		CreatedAt:           u.CreatedAt,
	}
}

type CreateStationInput struct {
	Slug        string
	Name        string
	Description string
	Genre       string
	Timezone    string
	DSPPreset   string
	EnableHLS   bool
}

// CreateStation registers a new isolated station with default MP3 + Ogg Vorbis mounts
// (and optional HLS), allocating dedicated loopback Icecast and DJ ports.
func (s *Store) CreateStation(in CreateStationInput) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if !validSlugRe.MatchString(slug) {
		return nil, ErrInvalidSlug
	}
	for _, existing := range s.data.Stations {
		if existing.Slug == slug {
			return nil, ErrDuplicateStation
		}
	}

	idx := len(s.data.Stations)
	icePort := uint16(18000 + idx*10)
	djPort := uint16(18005 + idx*10)

	srcPass, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	admPass, err := randomHex(16)
	if err != nil {
		return nil, err
	}

	mediaDir := filepath.Join(s.dataDir, "locations", "default-media", slug)
	recDir := filepath.Join(s.dataDir, "locations", "default-recordings", slug)
	podDir := filepath.Join(s.dataDir, "locations", "default-podcasts", slug)
	for _, d := range []string{mediaDir, recDir, podDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("mkdir station storage: %w", err)
		}
	}
	webdjSecret, err := randomHex(16)
	if err != nil {
		return nil, err
	}

	preset := in.DSPPreset
	if preset == "" {
		preset = "classical"
	}
	if err := ValidateDSPPreset(preset); err != nil {
		return nil, err
	}
	tz := in.Timezone
	if tz == "" {
		tz = "UTC"
	}
	if err := ValidateTimezone(tz); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = slug
	}

	var hlsVariants []HLSVariantConfig
	if in.EnableHLS {
		hlsVariants = []HLSVariantConfig{
			{Name: "aac_128", BitrateKbps: 128},
		}
	}

	defaultMode := playlist.ModeTrackShuffle
	defaultMP3Encoder := "rusty_mp3"
	if preset == "classical" {
		defaultMode = playlist.ModeAlbumShuffle
		defaultMP3Encoder = "mp3lame_rs"
	}

	st := Station{
		ID:                    int64(idx + 1),
		Slug:                  slug,
		Name:                  name,
		Description:           strings.TrimSpace(in.Description),
		Genre:                 strings.TrimSpace(in.Genre),
		Timezone:              tz,
		MediaDir:              mediaDir,
		RecordingsDir:         recDir,
		PodcastsDir:           podDir,
		IcecastLoopbackPort:   icePort,
		DJLoopbackPort:        djPort,
		IcecastSourcePassword: srcPass,
		IcecastAdminPassword:  admPass,
		DSPPreset:             preset,
		ShareEncoders:         false,
		RecordLiveDJ:          false,
		DJCrossfadeMs:         1200,
		DJReconnectGraceMs:    3000,
		DJAccounts: []DJAccount{
			{Username: "__webdj__", Password: webdjSecret, DisplayName: "Studio WebDJ"},
		},
		EnableHLS:             in.EnableHLS,
		HLSSegmentLengthSec:   4,
		HLSSegmentsInPlaylist: 5,
		HLSSegmentsOverhead:   2,
		Mounts: []MountConfig{
			{
				MountPath:    "/radio.mp3",
				DisplayName:  "192 kbps MP3",
				Format:       "mp3",
				MP3Encoder:   defaultMP3Encoder,
				BitrateKbps:  192,
				IsDefault:    true,
				IsPublic:     false,
				EnableAutoDJ: true,
			},
			{
				MountPath:    "/radio.ogg",
				DisplayName:  "128 kbps Ogg Vorbis",
				Format:       "ogg_vorbis",
				BitrateKbps:  128,
				IsDefault:    false,
				IsPublic:     false,
				EnableAutoDJ: true,
			},
		},
		HLSVariants: hlsVariants,
		Playlists: []playlist.Playlist{
			playlist.DefaultGeneralPlaylist(defaultMode),
		},
		PodcastConfig: podcast.DefaultConfig(name),
		CreatedAt:     time.Now().UTC(),
	}

	s.data.Stations = append(s.data.Stations, persistedStation{
		Station:        st,
		SourcePassword: srcPass,
		AdminPassword:  admPass,
		DJSecrets:      st.DJAccounts,
	})
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *Store) ListStations() []Station {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Station, len(s.data.Stations))
	for i, ps := range s.data.Stations {
		out[i] = ps.Station.Clone()
	}
	return out
}

func (s *Store) ListMetadataServices() []MetadataServiceConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys := make([]string, 0, len(s.data.MetadataServices))
	for k := range s.data.MetadataServices {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]MetadataServiceConfig, 0, len(keys))
	for _, k := range keys {
		out = append(out, s.data.MetadataServices[k])
	}
	return out
}

// UpdateMetadataService updates an opt-in online metadata provider (`musicbrainz`,
// `gnudb`, `lastfm` — all OFF by default). MusicBrainz requires a ContactUserAgent
// string when enabled; Last.fm API keys are stored write-only and never echoed back.
func (s *Store) UpdateMetadataService(serviceKey string, enabled bool, endpointURL, contactUserAgent, apiKeyPlain string) (*MetadataServiceConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := strings.ToLower(strings.TrimSpace(serviceKey))
	cfg, ok := s.data.MetadataServices[key]
	if !ok {
		return nil, fmt.Errorf("state: unknown metadata service %q (expected musicbrainz, gnudb, lastfm)", serviceKey)
	}
	if key == "musicbrainz" && enabled && strings.TrimSpace(contactUserAgent) == "" && cfg.ContactUserAgent == "" {
		return nil, errors.New("state: MusicBrainz / Cover Art Archive requires a contact User-Agent string when enabled")
	}
	cfg.Enabled = enabled
	if strings.TrimSpace(endpointURL) != "" {
		cfg.EndpointURL = strings.TrimSpace(endpointURL)
	}
	if strings.TrimSpace(contactUserAgent) != "" {
		cfg.ContactUserAgent = strings.TrimSpace(contactUserAgent)
	}
	if strings.TrimSpace(apiKeyPlain) != "" {
		// Write-only obfuscated/MAC-bound key storage; redacted in all API & log views
		sum := sha256.Sum256([]byte("lastfm-key:" + strings.TrimSpace(apiKeyPlain)))
		cfg.apiKeyCipherHex = hex.EncodeToString(sum[:])
		cfg.HasEncryptedAPIKey = true
	}
	if key == "lastfm" && enabled && !cfg.HasEncryptedAPIKey {
		return nil, errors.New("state: Last.fm requires an API key before enabling")
	}

	s.data.MetadataServices[key] = cfg
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := cfg
	return &out, nil
}

// SaveUploadedMediaFile writes a browser-uploaded audio file confinement-safely inside
// `<station.MediaDir>/<relativePath>` (preserving `Artist/Album/Track.ext` folder trees).
func (s *Store) SaveUploadedMediaFile(stationSlug, relativePath string, src io.Reader) (string, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return "", err
	}
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(strings.ReplaceAll(relativePath, "\\", "/"), "/")))
	if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) || strings.EqualFold(filepath.Base(cleanRel), ".shostakovich-sentinel") {
		return "", errors.New("state: invalid upload relative path")
	}
	root := filepath.Clean(st.MediaDir)
	dst := filepath.Join(root, cleanRel)
	if !strings.HasPrefix(dst, root+string(os.PathSeparator)) {
		return "", errors.New("state: upload path escapes station media directory")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return "", err
	}
	tmp := dst + ".upload.tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(f, io.LimitReader(src, 2*1024*1024*1024)) // 2 GiB safety cap per file
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return filepath.ToSlash(cleanRel), nil
}

func (s *Store) GetStation(slug string) (*Station, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	clean := strings.ToLower(strings.TrimSpace(slug))
	for _, ps := range s.data.Stations {
		if ps.Slug == clean {
			stCopy := ps.Station.Clone()
			return &stCopy, nil
		}
	}
	return nil, ErrStationNotFound
}

// ScanStationCatalog inspects Storage -> Artist -> Album Folder -> Ordered Tracks for a station,
// overlaying any cached offline BS.1770 loudness, DRM, and clipping measurements.
func (s *Store) ScanStationCatalog(slug string) (*playlist.LibraryCatalog, error) {
	st, err := s.GetStation(slug)
	if err != nil {
		return nil, err
	}
	cat := scanAndOverlayCatalog(*st)
	return &cat, nil
}

func scanAndOverlayCatalog(st Station) playlist.LibraryCatalog {
	cat := playlist.ScanLibraryHierarchy([]playlist.StorageRoot{
		{Name: "default", Path: st.MediaDir},
	})
	if len(st.MediaAnalysis) == 0 {
		return cat
	}
	for i := range cat.Albums {
		for j := range cat.Albums[i].Tracks {
			trk := &cat.Albums[i].Tracks[j]
			if m, ok := st.MediaAnalysis[trk.RelativePath]; ok {
				trk.TrackLUFS = m.IntegratedLUFS
				trk.AlbumLUFS = m.AlbumIntegratedLUFS
				trk.IsClipped = m.IsClipped
				trk.IsEncrypted = trk.IsEncrypted || m.IsEncrypted
				trk.ClippedPlayCount = m.ClippedPlayCount
				trk.CueInFrames48k = m.CueInFrames48k
				trk.CueOutFrames48k = m.CueOutFrames48k
				trk.CrossfadeMs = m.CrossfadeMs
				if m.OverrideTitle != "" {
					trk.Title = m.OverrideTitle
				}
				if m.OverrideArtist != "" {
					trk.Artist = m.OverrideArtist
				}
				if m.OverrideAlbum != "" {
					trk.Album = m.OverrideAlbum
				}
				if m.OverrideComposer != "" {
					trk.Composer = m.OverrideComposer
				}
				if m.OverrideDiscNumber != nil && *m.OverrideDiscNumber > 0 {
					trk.DiscNumber = int(*m.OverrideDiscNumber)
				}
				if m.OverrideTrackNumber != nil && *m.OverrideTrackNumber > 0 {
					trk.TrackNumber = int(*m.OverrideTrackNumber)
				}
				if cat.Albums[i].AlbumLUFS == nil && m.AlbumIntegratedLUFS != nil {
					cat.Albums[i].AlbumLUFS = m.AlbumIntegratedLUFS
				}
			}
		}
		sort.SliceStable(cat.Albums[i].Tracks, func(a, b int) bool {
			ta, tb := cat.Albums[i].Tracks[a], cat.Albums[i].Tracks[b]
			if ta.DiscNumber != tb.DiscNumber {
				return ta.DiscNumber < tb.DiscNumber
			}
			if ta.TrackNumber != tb.TrackNumber {
				return ta.TrackNumber < tb.TrackNumber
			}
			return ta.RelativePath < tb.RelativePath
		})
	}
	return cat
}

var validLuaSlots = map[string]bool{
	"top":           true,
	"pre_playlists": true,
	"pre_live":      true,
	"pre_crossfade": true,
	"main":          true,
	"bottom":        true,
}

// UpsertDJAccount creates or updates a Live DJ streamer account on a station.
func (s *Store) UpsertDJAccount(stationSlug, username, password, displayName string) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	user := strings.TrimSpace(username)
	if user == "" || len(password) < 8 {
		return nil, errors.New("state: DJ username required and password must be at least 8 characters")
	}
	disp := strings.TrimSpace(displayName)
	if disp == "" {
		disp = user
	}

	ps := &s.data.Stations[idx]
	acct := DJAccount{Username: user, Password: password, DisplayName: disp}
	replaced := false
	for i := range ps.DJSecrets {
		if strings.EqualFold(ps.DJSecrets[i].Username, user) {
			ps.DJSecrets[i] = acct
			replaced = true
			break
		}
	}
	if !replaced {
		ps.DJSecrets = append(ps.DJSecrets, acct)
	}
	ps.Station.DJAccounts = ps.DJSecrets
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := ps.Station.Clone()
	return &stCopy, nil
}

// ListDJAccountsRedacted returns a station's external DJ streamer accounts with passwords stripped.
func (s *Store) ListDJAccountsRedacted(stationSlug string) ([]DJAccount, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return nil, err
	}
	var out []DJAccount
	for _, a := range st.DJAccounts {
		if a.Username == "__webdj__" {
			continue
		}
		out = append(out, DJAccount{Username: a.Username, DisplayName: a.DisplayName})
	}
	return out, nil
}

// UpsertLuaHook saves one of the 6 ordered Lua 5.4 hook slots on a station.
func (s *Store) UpsertLuaHook(stationSlug, slot string, isEnabled bool, scriptSource string) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	cleanSlot := strings.ToLower(strings.TrimSpace(slot))
	if !validLuaSlots[cleanSlot] {
		return nil, fmt.Errorf("state: unknown lua hook slot %q (expected top, pre_playlists, pre_live, pre_crossfade, main, bottom)", slot)
	}

	st := &s.data.Stations[idx].Station
	hook := LuaHookConfig{Slot: cleanSlot, IsEnabled: isEnabled, ScriptSource: scriptSource}
	replaced := false
	for i := range st.LuaHooks {
		if st.LuaHooks[i].Slot == cleanSlot {
			st.LuaHooks[i] = hook
			replaced = true
			break
		}
	}
	if !replaced {
		st.LuaHooks = append(st.LuaHooks, hook)
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// UpdateBroadcastSettings updates a station's open broadcast DSP preset, encoder-sharing
// toggle, live DJ recording flag, and DJ takeover crossfade duration.
func (s *Store) UpdateBroadcastSettings(stationSlug, dspPreset string, shareEncoders, recordLiveDJ bool, djCrossfadeMs uint32) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	if dspPreset != "" {
		if err := ValidateDSPPreset(dspPreset); err != nil {
			return nil, err
		}
		st.DSPPreset = dspPreset
	}
	st.ShareEncoders = shareEncoders
	st.RecordLiveDJ = recordLiveDJ
	if djCrossfadeMs > 0 {
		st.DJCrossfadeMs = djCrossfadeMs
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// SetHLSSettings toggles HTTP Live Streaming (HLS) ON or OFF on an existing station and updates
// its segment length and adaptive bitrate variants dynamically.
func (s *Store) SetHLSSettings(stationSlug string, enableHLS bool, segmentLenSec uint16, bitratesKbps []uint32) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	st.EnableHLS = enableHLS
	if segmentLenSec >= 1 && segmentLenSec <= 30 {
		st.HLSSegmentLengthSec = segmentLenSec
	} else if st.HLSSegmentLengthSec == 0 {
		st.HLSSegmentLengthSec = 4
	}
	if st.HLSSegmentsInPlaylist == 0 {
		st.HLSSegmentsInPlaylist = 5
	}
	if st.HLSSegmentsOverhead == 0 {
		st.HLSSegmentsOverhead = 2
	}

	if len(bitratesKbps) > 0 {
		seen := make(map[uint32]bool)
		var vars []HLSVariantConfig
		for _, br := range bitratesKbps {
			if br < 32 || br > 320 || seen[br] {
				continue
			}
			seen[br] = true
			vars = append(vars, HLSVariantConfig{
				Name:        fmt.Sprintf("aac_%d", br),
				BitrateKbps: uint16(br),
			})
		}
		if len(vars) > 0 {
			sort.Slice(vars, func(i, j int) bool { return vars[i].BitrateKbps > vars[j].BitrateKbps })
			st.HLSVariants = vars
		}
	}
	if st.EnableHLS && len(st.HLSVariants) == 0 {
		st.HLSVariants = []HLSVariantConfig{
			{Name: "aac_128", BitrateKbps: 128},
		}
	}

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// ApplyLibraryAnalysisReport ingests the JSON report produced by
// `shostakovich-engine --analyze-library <media-dir>`, preserving existing
// clipped_play_count counters across re-scans.
func (s *Store) ApplyLibraryAnalysisReport(stationSlug string, reportJSON []byte) (tracksCount, clippedCount, encryptedCount int, err error) {
	var parsed struct {
		Albums []struct {
			RelativeDir         string   `json:"relative_dir"`
			AlbumIntegratedLUFS *float32 `json:"album_integrated_lufs"`
			Tracks              []struct {
				RelativePath      string   `json:"relative_path"`
				IntegratedLUFS    *float32 `json:"integrated_lufs"`
				TruePeakDBFS      float32  `json:"true_peak_dbfs"`
				DurationFrames48k uint64   `json:"duration_frames_48k"`
				IsClipped         bool     `json:"is_clipped"`
				IsEncrypted       bool     `json:"is_encrypted"`
			} `json:"tracks"`
		} `json:"albums"`
	}
	if err := json.Unmarshal(reportJSON, &parsed); err != nil {
		return 0, 0, 0, fmt.Errorf("parse engine loudness report: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return 0, 0, 0, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	if st.MediaAnalysis == nil {
		st.MediaAnalysis = make(map[string]MediaAnalysisEntry)
	}

	for _, alb := range parsed.Albums {
		for _, trk := range alb.Tracks {
			prev := st.MediaAnalysis[trk.RelativePath]
			st.MediaAnalysis[trk.RelativePath] = MediaAnalysisEntry{
				RelativePath:        trk.RelativePath,
				IntegratedLUFS:      trk.IntegratedLUFS,
				AlbumIntegratedLUFS: alb.AlbumIntegratedLUFS,
				TruePeakDBFS:        trk.TruePeakDBFS,
				DurationFrames48k:   trk.DurationFrames48k,
				IsClipped:           trk.IsClipped,
				IsEncrypted:         trk.IsEncrypted,
				ClippedPlayCount:    prev.ClippedPlayCount,
				CueInFrames48k:      prev.CueInFrames48k,
				CueOutFrames48k:     prev.CueOutFrames48k,
				CrossfadeMs:         prev.CrossfadeMs,
			}
			tracksCount++
			if trk.IsClipped {
				clippedCount++
			}
			if trk.IsEncrypted {
				encryptedCount++
			}
		}
	}

	if err := s.saveLocked(); err != nil {
		return 0, 0, 0, err
	}
	return tracksCount, clippedCount, encryptedCount, nil
}

// ListFlaggedAndQuarantinedMedia returns all DRM-encrypted ("encrypted, cannot play") and
// digitally clipped tracks (including >=2-play quarantined files) for operator review.
func (s *Store) ListFlaggedAndQuarantinedMedia(stationSlug string) ([]MediaAnalysisEntry, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return nil, err
	}
	var out []MediaAnalysisEntry
	for _, m := range st.MediaAnalysis {
		if m.IsEncrypted || m.IsClipped {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelativePath < out[j].RelativePath })
	return out, nil
}

// SetMediaCueOverlay saves sample-accurate 48 kHz cue-in, cue-out, and track-mode crossfade
// settings for a track without altering the underlying audio file on disk.
func (s *Store) SetMediaCueOverlay(stationSlug, relativePath string, cueInFrames, cueOutFrames *uint64, crossfadeMs *uint32) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	cleanRel := strings.Trim(strings.ReplaceAll(relativePath, "\\", "/"), "/")
	if cleanRel == "" {
		return nil, errors.New("state: relative_path is required")
	}
	if cueInFrames != nil && cueOutFrames != nil && *cueOutFrames <= *cueInFrames {
		return nil, errors.New("state: cue_out_frames_48k must be greater than cue_in_frames_48k")
	}

	st := &s.data.Stations[idx].Station
	if st.MediaAnalysis == nil {
		st.MediaAnalysis = make(map[string]MediaAnalysisEntry)
	}
	entry := st.MediaAnalysis[cleanRel]
	entry.RelativePath = cleanRel
	entry.CueInFrames48k = cueInFrames
	entry.CueOutFrames48k = cueOutFrames
	entry.CrossfadeMs = crossfadeMs
	st.MediaAnalysis[cleanRel] = entry

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// ResolveInternalWebDJCredentials returns (or auto-provisions) the loopback credential pair
// used by the authenticated in-browser WebDJ WebSocket relay.
func (s *Store) ResolveInternalWebDJCredentials(stationSlug string) (djPort uint16, username, password string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return 0, "", "", ErrStationNotFound
	}
	ps := &s.data.Stations[idx]
	for _, a := range ps.DJSecrets {
		if a.Username == "__webdj__" && a.Password != "" {
			return ps.Station.DJLoopbackPort, a.Username, a.Password, nil
		}
	}
	sec, err := randomHex(16)
	if err != nil {
		return 0, "", "", err
	}
	acct := DJAccount{Username: "__webdj__", Password: sec, DisplayName: "Studio WebDJ"}
	ps.DJSecrets = append(ps.DJSecrets, acct)
	ps.Station.DJAccounts = ps.DJSecrets
	_ = s.saveLocked()
	return ps.Station.DJLoopbackPort, acct.Username, acct.Password, nil
}

// UpdatePodcastConfig updates a station's RSS 2.0 podcast feed configuration.
func (s *Store) UpdatePodcastConfig(stationSlug string, cfg podcast.Config) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	if strings.TrimSpace(cfg.Title) == "" {
		cfg.Title = st.Name + " Broadcast Archive"
	}
	if strings.TrimSpace(cfg.Language) == "" {
		cfg.Language = "en"
	}
	if strings.TrimSpace(cfg.Category) == "" {
		cfg.Category = "Music"
	}
	st.PodcastConfig = cfg
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// ListStationRecordings returns filenames inside the station's RecordingsDir (e.g. recorded Live DJ MP3s).
func (s *Store) ListStationRecordings(stationSlug string) ([]string, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(st.RecordingsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// PublishRecordingToPodcast copies a recorded broadcast from RecordingsDir (or accepts an
// already-staged filename inside PodcastsDir) into PodcastsDir and appends a published RSS episode.
func (s *Store) PublishRecordingToPodcast(stationSlug, recordingFilename, title, description string) (*podcast.Episode, *Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	cleanName := filepath.Base(strings.TrimSpace(recordingFilename))
	if cleanName == "." || cleanName == "" || strings.HasPrefix(cleanName, ".") {
		return nil, nil, errors.New("state: valid audio filename required")
	}
	if st.PodcastsDir == "" {
		st.PodcastsDir = filepath.Join(s.dataDir, "locations", "default-podcasts", st.Slug)
	}
	if err := os.MkdirAll(st.PodcastsDir, 0o750); err != nil {
		return nil, nil, err
	}

	dstPath := filepath.Join(st.PodcastsDir, cleanName)
	if _, err := os.Stat(dstPath); os.IsNotExist(err) {
		srcPath := filepath.Join(st.RecordingsDir, cleanName)
		inF, openErr := os.Open(srcPath)
		if openErr != nil {
			return nil, nil, fmt.Errorf("state: recording %q not found: %w", cleanName, openErr)
		}
		outF, createErr := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if createErr != nil {
			_ = inF.Close()
			return nil, nil, createErr
		}
		_, copyErr := io.Copy(outF, inF)
		_ = inF.Close()
		_ = outF.Close()
		if copyErr != nil {
			return nil, nil, copyErr
		}
	}

	info, err := os.Stat(dstPath)
	if err != nil {
		return nil, nil, err
	}
	guidHex, _ := randomHex(8)
	if strings.TrimSpace(title) == "" {
		title = strings.TrimSuffix(cleanName, filepath.Ext(cleanName))
	}
	mime := "audio/mpeg"
	switch strings.ToLower(filepath.Ext(cleanName)) {
	case ".ogg", ".opus":
		mime = "audio/ogg"
	case ".m4a", ".aac":
		mime = "audio/mp4"
	case ".flac":
		mime = "audio/flac"
	}

	ep := podcast.Episode{
		GUID:          st.Slug + "-" + guidHex,
		Title:         strings.TrimSpace(title),
		Description:   strings.TrimSpace(description),
		AudioFilename: cleanName,
		MIMEType:      mime,
		FileSizeBytes: info.Size(),
		PublishedAt:   time.Now().UTC(),
	}
	st.PodcastEpisodes = append(st.PodcastEpisodes, ep)
	st.PodcastConfig.IsEnabled = true

	if err := s.saveLocked(); err != nil {
		return nil, nil, err
	}
	stCopy := st.Clone()
	return &ep, &stCopy, nil
}

func (s *Store) findStationIndexLocked(slug string) int {
	clean := strings.ToLower(strings.TrimSpace(slug))
	for i := range s.data.Stations {
		if s.data.Stations[i].Slug == clean {
			return i
		}
	}
	return -1
}

// NormalizeMP3Encoder canonicalizes MP3 encoder selection strings to "rusty_mp3" or "mp3lame_rs".
func NormalizeMP3Encoder(enc string, dspPreset string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "":
		if dspPreset == "classical" {
			return "mp3lame_rs", nil
		}
		return "rusty_mp3", nil
	case "rusty_mp3", "rusty", "fast":
		return "rusty_mp3", nil
	case "mp3lame_rs", "mp3lame-rs", "lame", "classical":
		return "mp3lame_rs", nil
	default:
		return "", fmt.Errorf("state: unsupported mp3_encoder %q (expected rusty_mp3 or mp3lame_rs)", enc)
	}
}

// SetStationLoopbackPorts overrides a station's loopback Icecast and Live DJ ports
// (used by isolated qualification harnesses or operators re-allocating local ports).
func (s *Store) SetStationLoopbackPorts(stationSlug string, icecastPort, djPort uint16) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stIdx := s.findStationIndexLocked(stationSlug)
	if stIdx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[stIdx].Station
	if icecastPort >= 1024 {
		st.IcecastLoopbackPort = icecastPort
	}
	if djPort >= 1024 {
		st.DJLoopbackPort = djPort
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// UpsertMount creates or updates an Icecast output mount on a station (including per-mount
// MP3 encoder choice between `rusty_mp3` and `mp3lame_rs`).
func (s *Store) UpsertMount(stationSlug string, m MountConfig) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stIdx := s.findStationIndexLocked(stationSlug)
	if stIdx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[stIdx].Station

	m.MountPath = strings.TrimSpace(m.MountPath)
	if m.MountPath == "" {
		return nil, errors.New("state: mount_path is required (e.g. /radio.mp3)")
	}
	if !strings.HasPrefix(m.MountPath, "/") {
		m.MountPath = "/" + m.MountPath
	}

	switch strings.ToLower(strings.TrimSpace(m.Format)) {
	case "", "mp3":
		m.Format = "mp3"
		enc, err := NormalizeMP3Encoder(m.MP3Encoder, st.DSPPreset)
		if err != nil {
			return nil, err
		}
		m.MP3Encoder = enc
	case "ogg_vorbis", "vorbis", "ogg":
		m.Format = "ogg_vorbis"
		m.MP3Encoder = ""
	case "aac_lc", "aac":
		m.Format = "aac_lc"
		m.MP3Encoder = ""
	default:
		return nil, fmt.Errorf("state: unsupported mount format %q", m.Format)
	}

	if m.BitrateKbps < 32 || m.BitrateKbps > 320 {
		m.BitrateKbps = 192
	}
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	if m.DisplayName == "" {
		switch m.Format {
		case "mp3":
			m.DisplayName = fmt.Sprintf("%d kbps MP3", m.BitrateKbps)
		case "ogg_vorbis":
			m.DisplayName = fmt.Sprintf("%d kbps Ogg Vorbis", m.BitrateKbps)
		case "aac_lc":
			m.DisplayName = fmt.Sprintf("%d kbps AAC", m.BitrateKbps)
		default:
			m.DisplayName = fmt.Sprintf("%d kbps %s", m.BitrateKbps, m.Format)
		}
	}

	if m.IsDefault {
		for i := range st.Mounts {
			st.Mounts[i].IsDefault = false
		}
	}

	replaced := false
	for i := range st.Mounts {
		if strings.EqualFold(st.Mounts[i].MountPath, m.MountPath) {
			st.Mounts[i] = m
			replaced = true
			break
		}
	}
	if !replaced {
		st.Mounts = append(st.Mounts, m)
	}

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// UpsertPlaylist creates or updates a Broadcast-Unit playlist (matched case-insensitively by Name or ID)
// on the given station and persists platform state atomically.
func (s *Store) UpsertPlaylist(stationSlug string, pl playlist.Playlist) (*playlist.Playlist, *Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cleanSlug := strings.ToLower(strings.TrimSpace(stationSlug))
	stIdx := -1
	for i := range s.data.Stations {
		if s.data.Stations[i].Slug == cleanSlug {
			stIdx = i
			break
		}
	}
	if stIdx < 0 {
		return nil, nil, ErrStationNotFound
	}

	pl.Name = strings.TrimSpace(pl.Name)
	if pl.Name == "" {
		return nil, nil, errors.New("state: playlist name is required")
	}
	switch pl.PlayMode {
	case "random_albums", playlist.ModeAlbumShuffle:
		pl.PlayMode = playlist.ModeAlbumShuffle
	case "", "random_tracks", playlist.ModeTrackShuffle:
		pl.PlayMode = playlist.ModeTrackShuffle
	case "sequential_albums", playlist.ModeAlbumSequential:
		pl.PlayMode = playlist.ModeAlbumSequential
	case "sequential_tracks", playlist.ModeTrackSequential:
		pl.PlayMode = playlist.ModeTrackSequential
	default:
		return nil, nil, fmt.Errorf("state: unsupported play_mode %q", pl.PlayMode)
	}
	if pl.Priority <= 0 {
		pl.Priority = 10
	}
	if pl.Priority > 100 {
		pl.Priority = 100
	}
	if pl.Weight <= 0 {
		pl.Weight = 10
	}
	if pl.Weight > 100 {
		pl.Weight = 100
	}

	st := &s.data.Stations[stIdx].Station
	replaced := false
	var maxID int64
	for i := range st.Playlists {
		if st.Playlists[i].ID > maxID {
			maxID = st.Playlists[i].ID
		}
		if (pl.ID > 0 && st.Playlists[i].ID == pl.ID) || strings.EqualFold(st.Playlists[i].Name, pl.Name) {
			pl.ID = st.Playlists[i].ID
			st.Playlists[i] = pl
			replaced = true
		}
	}
	if !replaced {
		pl.ID = maxID + 1
		st.Playlists = append(st.Playlists, pl)
	}

	if err := s.saveLocked(); err != nil {
		return nil, nil, err
	}
	stCopy := st.Clone()
	plCopy := pl
	return &plCopy, &stCopy, nil
}

// DeletePlaylist removes a playlist by ID from a station (refusing only if id <= 0).
func (s *Store) DeletePlaylist(stationSlug string, playlistID int64) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	kept := make([]playlist.Playlist, 0, len(st.Playlists))
	removed := false
	for _, p := range st.Playlists {
		if p.ID == playlistID {
			removed = true
			continue
		}
		kept = append(kept, p)
	}
	if !removed {
		return nil, errors.New("state: playlist not found")
	}
	st.Playlists = kept
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// SetPlaylistEnabled toggles `IsEnabled` on an existing playlist by ID.
func (s *Store) SetPlaylistEnabled(stationSlug string, playlistID int64, enabled bool) (*playlist.Playlist, *Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	for i := range st.Playlists {
		if st.Playlists[i].ID == playlistID {
			st.Playlists[i].IsEnabled = enabled
			if err := s.saveLocked(); err != nil {
				return nil, nil, err
			}
			plCopy := clonePlaylist(st.Playlists[i])
			stCopy := st.Clone()
			return &plCopy, &stCopy, nil
		}
	}
	return nil, nil, errors.New("state: playlist not found")
}

// AddItemsToPlaylist appends deduplicated folder Scopes and/or curated TrackPaths to a station playlist.
func (s *Store) AddItemsToPlaylist(
	stationSlug string,
	playlistID int64,
	scopes []playlist.PlaylistScope,
	trackPaths []string,
) (*playlist.Playlist, *Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	target := -1
	for i := range st.Playlists {
		if st.Playlists[i].ID == playlistID {
			target = i
			break
		}
	}
	if target < 0 {
		return nil, nil, errors.New("state: playlist not found")
	}
	pl := &st.Playlists[target]

	for _, sc := range scopes {
		sc.ArtistFolder = strings.Trim(strings.ReplaceAll(strings.TrimSpace(sc.ArtistFolder), "\\", "/"), "/")
		sc.AlbumFolder = strings.Trim(strings.ReplaceAll(strings.TrimSpace(sc.AlbumFolder), "\\", "/"), "/")
		if sc.ArtistFolder == "" && sc.AlbumFolder == "" && sc.StorageName == "" {
			continue
		}
		dup := false
		for _, ex := range pl.Scopes {
			if strings.EqualFold(ex.StorageName, sc.StorageName) &&
				strings.EqualFold(ex.ArtistFolder, sc.ArtistFolder) &&
				strings.EqualFold(ex.AlbumFolder, sc.AlbumFolder) &&
				ex.IsExclude == sc.IsExclude {
				dup = true
				break
			}
		}
		if !dup {
			pl.Scopes = append(pl.Scopes, sc)
		}
	}

	existingTracks := make(map[string]bool, len(pl.TrackPaths))
	for _, tp := range pl.TrackPaths {
		existingTracks[strings.ToLower(tp)] = true
	}
	for _, rawRel := range trackPaths {
		clean := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/"), "/")
		if clean == "" || existingTracks[strings.ToLower(clean)] {
			continue
		}
		existingTracks[strings.ToLower(clean)] = true
		pl.TrackPaths = append(pl.TrackPaths, clean)
	}

	if err := s.saveLocked(); err != nil {
		return nil, nil, err
	}
	plCopy := clonePlaylist(*pl)
	stCopy := st.Clone()
	return &plCopy, &stCopy, nil
}

// MediaMetadataInput specifies non-destructive library tag & track/disc ordering overrides.
type MediaMetadataInput struct {
	RelativePath string  `json:"relative_path"`
	Title        string  `json:"title"`
	Artist       string  `json:"artist"`
	Album        string  `json:"album"`
	Composer     string  `json:"composer"`
	DiscNumber   *uint16 `json:"disc_number,omitempty"`
	TrackNumber  *uint32 `json:"track_number,omitempty"`
}

// SetMediaMetadataOverlay stores non-destructive tag & disc/track number overrides for a library file
// (preserving read-only ZFS/host master audio files untouched on disk).
func (s *Store) SetMediaMetadataOverlay(stationSlug string, in MediaMetadataInput) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	cleanRel := strings.Trim(strings.ReplaceAll(strings.TrimSpace(in.RelativePath), "\\", "/"), "/")
	if cleanRel == "" || strings.Contains(cleanRel, "..") {
		return nil, errors.New("state: invalid relative_path")
	}
	st := &s.data.Stations[idx].Station
	if st.MediaAnalysis == nil {
		st.MediaAnalysis = make(map[string]MediaAnalysisEntry)
	}
	entry := st.MediaAnalysis[cleanRel]
	entry.RelativePath = cleanRel
	entry.OverrideTitle = strings.TrimSpace(in.Title)
	entry.OverrideArtist = strings.TrimSpace(in.Artist)
	entry.OverrideAlbum = strings.TrimSpace(in.Album)
	entry.OverrideComposer = strings.TrimSpace(in.Composer)
	entry.OverrideDiscNumber = in.DiscNumber
	entry.OverrideTrackNumber = in.TrackNumber
	st.MediaAnalysis[cleanRel] = entry

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

func resolveConfinedMediaPath(mediaRoot, relativePath string) (cleanSlash string, absTarget string, err error) {
	raw := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(relativePath), "\\", "/"), "/")
	if raw == "" {
		return "", "", errors.New("state: empty relative media path")
	}
	cleanLocal := filepath.Clean(filepath.FromSlash(raw))
	if cleanLocal == "." || strings.HasPrefix(cleanLocal, "..") || filepath.IsAbs(cleanLocal) {
		return "", "", errors.New("state: media path escapes station root")
	}
	if strings.EqualFold(filepath.Base(cleanLocal), ".shostakovich-sentinel") {
		return "", "", errors.New("state: refusing to touch storage mount sentinel")
	}
	rootClean := filepath.Clean(mediaRoot)
	target := filepath.Join(rootClean, cleanLocal)
	if !strings.HasPrefix(target, rootClean+string(os.PathSeparator)) {
		return "", "", errors.New("state: media path escapes station root")
	}
	return filepath.ToSlash(cleanLocal), target, nil
}

// ResolveStationMediaFile validates confinement and returns the absolute on-disk path of an existing track.
func (s *Store) ResolveStationMediaFile(stationSlug, relativePath string) (string, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return "", err
	}
	_, absPath, err := resolveConfinedMediaPath(st.MediaDir, relativePath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return "", errors.New("state: media file not found")
	}
	return absPath, nil
}

// CreateMediaFolder creates an `Artist` or `Artist/Album` folder confinement-safely inside the station's MediaDir.
func (s *Store) CreateMediaFolder(stationSlug, relativeDir string) (string, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return "", err
	}
	cleanSlash, absPath, err := resolveConfinedMediaPath(st.MediaDir, relativeDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absPath, 0o750); err != nil {
		return "", err
	}
	return cleanSlash, nil
}

// RenameMediaPath renames or moves a file or folder inside the station's MediaDir and updates any
// cached loudness/cue overlays and curated playlist TrackPaths referencing it.
func (s *Store) RenameMediaPath(stationSlug, oldRel, newRel string) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	oldSlash, oldAbs, err := resolveConfinedMediaPath(st.MediaDir, oldRel)
	if err != nil {
		return nil, err
	}
	newSlash, newAbs, err := resolveConfinedMediaPath(st.MediaDir, newRel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o750); err != nil {
		return nil, err
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		return nil, err
	}

	if st.MediaAnalysis != nil {
		if m, ok := st.MediaAnalysis[oldSlash]; ok {
			delete(st.MediaAnalysis, oldSlash)
			m.RelativePath = newSlash
			st.MediaAnalysis[newSlash] = m
		}
	}
	for i := range st.Playlists {
		for j, tp := range st.Playlists[i].TrackPaths {
			if strings.EqualFold(tp, oldSlash) {
				st.Playlists[i].TrackPaths[j] = newSlash
			}
		}
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// DeleteMediaPath deletes a file or folder confinement-safely inside the station's MediaDir
// and prunes any curated playlist references to it.
func (s *Store) DeleteMediaPath(stationSlug, relPath string) (*Station, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findStationIndexLocked(stationSlug)
	if idx < 0 {
		return nil, ErrStationNotFound
	}
	st := &s.data.Stations[idx].Station
	cleanSlash, absPath, err := resolveConfinedMediaPath(st.MediaDir, relPath)
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(absPath); err != nil {
		return nil, err
	}
	if st.MediaAnalysis != nil {
		delete(st.MediaAnalysis, cleanSlash)
	}
	prefixLower := strings.ToLower(cleanSlash) + "/"
	for i := range st.Playlists {
		var kept []string
		for _, tp := range st.Playlists[i].TrackPaths {
			low := strings.ToLower(tp)
			if low == strings.ToLower(cleanSlash) || strings.HasPrefix(low, prefixLower) {
				continue
			}
			kept = append(kept, tp)
		}
		st.Playlists[i].TrackPaths = kept
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	stCopy := st.Clone()
	return &stCopy, nil
}

// MediaFolderEntry represents a subfolder row inside the dedicated Music Files directory explorer.
type MediaFolderEntry struct {
	Name           string `json:"name"`
	RelativePath   string `json:"relative_path"`
	SubfolderCount int    `json:"subfolder_count"`
	TrackCount     int    `json:"track_count"`
}

// MediaFileEntry represents an audio file row inside the dedicated Music Files directory explorer.
type MediaFileEntry struct {
	FileName         string   `json:"file_name"`
	RelativePath     string   `json:"relative_path"`
	SizeBytes        int64    `json:"size_bytes"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Composer         string   `json:"composer"`
	Album            string   `json:"album"`
	DiscNumber       int      `json:"disc_number"`
	TrackNumber      int      `json:"track_number"`
	TrackLUFS        *float32 `json:"track_lufs,omitempty"`
	IsEncrypted      bool     `json:"is_encrypted"`
	IsClipped        bool     `json:"is_clipped"`
	ClippedPlayCount uint16   `json:"clipped_play_count"`
	CueInFrames48k   *uint64  `json:"cue_in_frames_48k,omitempty"`
	CueOutFrames48k  *uint64  `json:"cue_out_frames_48k,omitempty"`
	CrossfadeMs      *uint32  `json:"crossfade_ms,omitempty"`
}

// MediaDirectoryListing is returned by BrowseMediaDirectory for the Music Files explorer panel.
type MediaDirectoryListing struct {
	CurrentDir string             `json:"current_dir"`
	AllFolders []string           `json:"all_folders"`
	TotalFiles int                `json:"total_files"`
	TotalBytes int64              `json:"total_bytes"`
	Folders    []MediaFolderEntry `json:"folders"`
	Files      []MediaFileEntry   `json:"files"`
}

// BrowseMediaDirectory lists folders (including empty newly-created folders) and audio files inside
// `relativeDir` (or across all subdirectories when `searchQuery` is non-empty).
func (s *Store) BrowseMediaDirectory(stationSlug, relativeDir, searchQuery string) (*MediaDirectoryListing, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return nil, err
	}
	cleanDir := ""
	if strings.TrimSpace(relativeDir) != "" {
		var dirErr error
		cleanDir, _, dirErr = resolveConfinedMediaPath(st.MediaDir, relativeDir)
		if dirErr != nil {
			return nil, dirErr
		}
	}

	cat := scanAndOverlayCatalog(*st)
	trackByRel := make(map[string]playlist.TrackEntry)
	for _, alb := range cat.Albums {
		for _, t := range alb.Tracks {
			trackByRel[strings.ToLower(t.RelativePath)] = t
		}
	}

	audioExt := map[string]bool{
		".flac": true, ".wav": true, ".aiff": true, ".aif": true,
		".mp3": true, ".ogg": true, ".opus": true, ".m4a": true,
		".aac": true, ".m4p": true,
	}

	allFolders := make([]string, 0)
	type diskAudio struct {
		rel  string
		name string
		size int64
	}
	allAudio := make([]diskAudio, 0)
	var totalBytes int64

	rootClean := filepath.Clean(st.MediaDir)
	_ = filepath.Walk(rootClean, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || p == rootClean {
			return nil
		}
		base := info.Name()
		if strings.HasPrefix(base, ".") {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relLocal, rErr := filepath.Rel(rootClean, p)
		if rErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(relLocal)
		if info.IsDir() {
			allFolders = append(allFolders, relSlash)
			return nil
		}
		ext := strings.ToLower(filepath.Ext(base))
		if audioExt[ext] {
			totalBytes += info.Size()
			allAudio = append(allAudio, diskAudio{
				rel:  relSlash,
				name: base,
				size: info.Size(),
			})
		}
		return nil
	})
	sort.Strings(allFolders)

	q := strings.ToLower(strings.TrimSpace(searchQuery))
	out := &MediaDirectoryListing{
		CurrentDir: cleanDir,
		AllFolders: allFolders,
		TotalFiles: len(allAudio),
		TotalBytes: totalBytes,
		Folders:    make([]MediaFolderEntry, 0),
		Files:      make([]MediaFileEntry, 0),
	}

	countFolderStats := func(fdRel string) (subs int, tracks int) {
		pref := fdRel + "/"
		for _, sub := range allFolders {
			if strings.HasPrefix(sub, pref) && !strings.Contains(sub[len(pref):], "/") {
				subs++
			}
		}
		for _, af := range allAudio {
			if strings.HasPrefix(af.rel, pref) {
				tracks++
			}
		}
		return
	}

	buildFileEntry := func(af diskAudio) MediaFileEntry {
		fe := MediaFileEntry{
			FileName:     af.name,
			RelativePath: af.rel,
			SizeBytes:    af.size,
			Title:        strings.TrimSuffix(af.name, filepath.Ext(af.name)),
			DiscNumber:   1,
			TrackNumber:  1,
		}
		if trk, ok := trackByRel[strings.ToLower(af.rel)]; ok {
			if trk.Title != "" {
				fe.Title = trk.Title
			}
			fe.Artist = trk.Artist
			fe.Composer = trk.Composer
			fe.Album = trk.Album
			fe.DiscNumber = trk.DiscNumber
			fe.TrackNumber = trk.TrackNumber
			fe.TrackLUFS = trk.TrackLUFS
			fe.IsEncrypted = trk.IsEncrypted
			fe.IsClipped = trk.IsClipped
			fe.ClippedPlayCount = trk.ClippedPlayCount
			fe.CueInFrames48k = trk.CueInFrames48k
			fe.CueOutFrames48k = trk.CueOutFrames48k
			fe.CrossfadeMs = trk.CrossfadeMs
		}
		return fe
	}

	if q != "" {
		for _, fd := range allFolders {
			if strings.Contains(strings.ToLower(fd), q) {
				subs, trks := countFolderStats(fd)
				out.Folders = append(out.Folders, MediaFolderEntry{
					Name:           fd,
					RelativePath:   fd,
					SubfolderCount: subs,
					TrackCount:     trks,
				})
			}
		}
		for _, af := range allAudio {
			fe := buildFileEntry(af)
			if strings.Contains(strings.ToLower(fe.RelativePath), q) ||
				strings.Contains(strings.ToLower(fe.Title), q) ||
				strings.Contains(strings.ToLower(fe.Artist), q) ||
				strings.Contains(strings.ToLower(fe.Album), q) ||
				strings.Contains(strings.ToLower(fe.Composer), q) {
				out.Files = append(out.Files, fe)
			}
		}
	} else {
		pref := ""
		if cleanDir != "" {
			pref = cleanDir + "/"
		}
		for _, fd := range allFolders {
			if cleanDir == "" {
				if !strings.Contains(fd, "/") {
					subs, trks := countFolderStats(fd)
					out.Folders = append(out.Folders, MediaFolderEntry{
						Name:           fd,
						RelativePath:   fd,
						SubfolderCount: subs,
						TrackCount:     trks,
					})
				}
			} else if strings.HasPrefix(fd, pref) {
				rest := fd[len(pref):]
				if rest != "" && !strings.Contains(rest, "/") {
					subs, trks := countFolderStats(fd)
					out.Folders = append(out.Folders, MediaFolderEntry{
						Name:           rest,
						RelativePath:   fd,
						SubfolderCount: subs,
						TrackCount:     trks,
					})
				}
			}
		}
		for _, af := range allAudio {
			parent := ""
			if idx := strings.LastIndex(af.rel, "/"); idx >= 0 {
				parent = af.rel[:idx]
			}
			if parent == cleanDir {
				out.Files = append(out.Files, buildFileEntry(af))
			}
		}
	}

	sort.SliceStable(out.Files, func(i, j int) bool {
		a, b := out.Files[i], out.Files[j]
		if a.DiscNumber != b.DiscNumber {
			return a.DiscNumber < b.DiscNumber
		}
		if a.TrackNumber != b.TrackNumber {
			return a.TrackNumber < b.TrackNumber
		}
		return a.RelativePath < b.RelativePath
	})
	return out, nil
}

// BuildManualUnit resolves an operator "Queue Next" request for either a whole album folder
// (artistFolder + albumFolder) or a specific track (relativePath) into an indivisible PlannedUnit.
func (s *Store) BuildManualUnit(stationSlug, artistFolder, albumFolder, trackRelativePath string) (*playlist.PlannedUnit, error) {
	st, err := s.GetStation(stationSlug)
	if err != nil {
		return nil, err
	}
	cat := playlist.ScanLibraryHierarchy([]playlist.StorageRoot{
		{Name: "default", Path: st.MediaDir},
	})

	if strings.TrimSpace(trackRelativePath) != "" {
		want := strings.ToLower(strings.Trim(strings.ReplaceAll(trackRelativePath, "\\", "/"), "/"))
		for _, alb := range cat.Albums {
			for _, trk := range alb.Tracks {
				if strings.ToLower(trk.RelativePath) == want {
					if trk.IsEncrypted {
						return nil, errors.New("state: track is DRM-encrypted, cannot play")
					}
					u := &playlist.PlannedUnit{
						UnitID:                    "manual:track:" + trk.RelativePath,
						Kind:                      "track",
						PlaylistName:              "Manual Queue",
						AlbumKey:                  alb.AlbumKey,
						ArtistKey:                 strings.ToLower(alb.Artist),
						AllowMidUnitIntermissions: true,
						Tracks: []playlist.PlannedTrack{{
							MediaID:          trk.MediaID,
							FilePath:         trk.FilePath,
							Title:            trk.Title,
							Artist:           trk.Artist,
							Album:            trk.Album,
							DiscNumber:       trk.DiscNumber,
							TrackNumber:      trk.TrackNumber,
							TrackLUFS:        trk.TrackLUFS,
							AlbumLUFS:        trk.AlbumLUFS,
							IsEncrypted:      trk.IsEncrypted,
							IsClipped:        trk.IsClipped,
							ClippedPlayCount: trk.ClippedPlayCount,
						}},
					}
					return u, nil
				}
			}
		}
		return nil, errors.New("state: requested track not found in station storage")
	}

	matched := playlist.MatchingAlbums(cat, []playlist.PlaylistScope{{
		ArtistFolder: strings.TrimSpace(artistFolder),
		AlbumFolder:  strings.TrimSpace(albumFolder),
	}})
	if len(matched) == 0 {
		return nil, errors.New("state: no playable album folder matched artist/album")
	}
	alb := matched[0]
	tracks := make([]playlist.PlannedTrack, 0, len(alb.Tracks))
	for _, trk := range alb.Tracks {
		tracks = append(tracks, playlist.PlannedTrack{
			MediaID:          trk.MediaID,
			FilePath:         trk.FilePath,
			Title:            trk.Title,
			Artist:           trk.Artist,
			Album:            trk.Album,
			DiscNumber:       trk.DiscNumber,
			TrackNumber:      trk.TrackNumber,
			TrackLUFS:        trk.TrackLUFS,
			AlbumLUFS:        trk.AlbumLUFS,
			IsEncrypted:      trk.IsEncrypted,
			IsClipped:        trk.IsClipped,
			ClippedPlayCount: trk.ClippedPlayCount,
		})
	}
	return &playlist.PlannedUnit{
		UnitID:                    "manual:album:" + alb.AlbumKey,
		Kind:                      "album",
		PlaylistName:              "Manual Queue",
		AlbumKey:                  alb.AlbumKey,
		ArtistKey:                 strings.ToLower(alb.Artist),
		PauseAfterMs:              2500,
		AllowMidUnitIntermissions: false,
		Tracks:                    tracks,
	}, nil
}

// BuildEngineSnapshot scans Storage -> Artist -> Album Folder -> Tracks in the station's
// MediaDir and plans autonomous Broadcast Units ready for shostakovich-engine.
func (s *Store) BuildEngineSnapshot(st Station) EngineSnapshot {
	return s.BuildEngineSnapshotAt(st, time.Now().UTC())
}

// BuildEngineSnapshotAt plans autonomous Broadcast Units evaluated at `now` in the station's IANA timezone.
func (s *Store) BuildEngineSnapshotAt(st Station, now time.Time) EngineSnapshot {
	s.mu.RLock()
	pubHost := s.data.PublicHost
	s.mu.RUnlock()

	cat := scanAndOverlayCatalog(st)
	pls := st.Playlists
	if len(pls) == 0 {
		mode := playlist.ModeTrackShuffle
		if st.DSPPreset == "classical" {
			mode = playlist.ModeAlbumShuffle
		}
		pls = []playlist.Playlist{playlist.DefaultGeneralPlaylist(mode)}
	}
	units := playlist.PlanBroadcastUnits(cat, pls, st.PlayHistory, now, st.Timezone, 24, nil)

	// Flatten legacy queue view as well for backwards-compatible inspection tools.
	var flatQueue []QueuedTrack
	for _, u := range units {
		for _, t := range u.Tracks {
			flatQueue = append(flatQueue, QueuedTrack{
				MediaID:          t.MediaID,
				FilePath:         t.FilePath,
				Title:            t.Title,
				Artist:           t.Artist,
				Album:            t.Album,
				TrackLUFS:        t.TrackLUFS,
				AlbumLUFS:        t.AlbumLUFS,
				IsEncrypted:      t.IsEncrypted,
				IsClipped:        t.IsClipped,
				ClippedPlayCount: t.ClippedPlayCount,
			})
		}
	}

	djCrossfade := st.DJCrossfadeMs
	if djCrossfade == 0 {
		djCrossfade = 1200
	}
	djGrace := st.DJReconnectGraceMs
	if djGrace == 0 {
		djGrace = 3000
	}

	normalizedMounts := make([]MountConfig, len(st.Mounts))
	copy(normalizedMounts, st.Mounts)
	for i := range normalizedMounts {
		if normalizedMounts[i].Format == "mp3" && normalizedMounts[i].MP3Encoder == "" {
			if st.DSPPreset == "classical" {
				normalizedMounts[i].MP3Encoder = "mp3lame_rs"
			} else {
				normalizedMounts[i].MP3Encoder = "rusty_mp3"
			}
		}
	}

	djAccts := st.DJAccounts
	if djAccts == nil {
		djAccts = []DJAccount{}
	}
	luaHooks := st.LuaHooks
	if luaHooks == nil {
		luaHooks = []LuaHookConfig{}
	}
	hlsVars := st.HLSVariants
	if hlsVars == nil {
		hlsVars = []HLSVariantConfig{}
	}
	if units == nil {
		units = []playlist.PlannedUnit{}
	}
	if flatQueue == nil {
		flatQueue = []QueuedTrack{}
	}

	return EngineSnapshot{
		StationSlug:           st.Slug,
		StationName:           st.Name,
		StationDescription:    st.Description,
		StationGenre:          st.Genre,
		PublicHost:            pubHost,
		IcecastLoopbackPort:   st.IcecastLoopbackPort,
		DJLoopbackPort:        st.DJLoopbackPort,
		IcecastSourceUser:     "source",
		IcecastSourcePassword: st.IcecastSourcePassword,
		DSPPreset:             st.DSPPreset,
		TargetLUFS:            -18.0,
		ShareEncoders:         st.ShareEncoders,
		DJAccounts:            djAccts,
		DJCrossfadeMs:         djCrossfade,
		DJReconnectGraceMs:    djGrace,
		RecordLiveDJ:          st.RecordLiveDJ,
		RecordingsDir:         st.RecordingsDir,
		LuaHooks:              luaHooks,
		Mounts:                normalizedMounts,
		EnableHLS:             st.EnableHLS,
		HLSSegmentLengthSec:   st.HLSSegmentLengthSec,
		HLSSegmentsInPlaylist: st.HLSSegmentsInPlaylist,
		HLSSegmentsOverhead:   st.HLSSegmentsOverhead,
		HLSVariants:           hlsVars,
		Units:                 units,
		Queue:                 flatQueue,
	}
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(&s.data, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(s.dataDir, "platform_state.json")
	if err := fsutil.WriteFileAtomic(dst, raw, 0o600, 0o750); err != nil {
		return err
	}
	if s.pgConn != nil {
		pgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.SavePlatformDocument(pgCtx, s.pgConn, raw, s.data.Lifecycle == LifecycleOwned, s.data.PublicHost); err != nil {
			return err
		}
	}
	return nil
}

func loadOrCreateClaimToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if len(tok) >= 32 {
			return tok, nil
		}
	}
	tok, err := randomHex(24)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write claim.token: %w", err)
	}
	return tok, nil
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func hashPassword(password string) (saltHex, hashHex string, err error) {
	saltHex, err = randomHex(16)
	if err != nil {
		return "", "", err
	}
	return saltHex, derivePasswordHex(password, saltHex), nil
}

// Iterative HMAC-SHA256 key stretching (210,000 rounds, OWASP recommendation for PBKDF2-SHA256,
// 100% stdlib with zero CGO or offline-build external dependencies).
func derivePasswordHex(password, saltHex string) string {
	acc := []byte(saltHex + ":" + password)
	key := []byte(password)
	for i := 0; i < 210_000; i++ {
		mac := hmac.New(sha256.New, key)
		mac.Write(acc)
		acc = mac.Sum(acc[:0])
	}
	return hex.EncodeToString(acc)
}
