// SPDX-License-Identifier: GPL-3.0-only

// Package web implements the loopback-only HTTP management server and REST API.
// Setup endpoints (/setup and /api/v1/setup/claim) return 404 Not Found permanently
// once the first platform owner has been claimed.
package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
	"github.com/anne-skydancer/shostakovich/control/internal/ops"
	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
	"github.com/anne-skydancer/shostakovich/control/internal/podcast"
	"github.com/anne-skydancer/shostakovich/control/internal/runner"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
)

type SFTPEndpointInfo struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	HostKey string `json:"host_key,omitempty"`
}

type Server struct {
	store          *state.Store
	runtimeDir     string
	sftpInfo       SFTPEndpointInfo
	onMediaChanged func(stationSlug string)
	sessionsMu     sync.RWMutex
	sessions       map[string]int64 // session token -> user ID
	maxUploadBytes int64
}

func NewServer(store *state.Store, runtimeDir string) *Server {
	return &Server{
		store:          store,
		runtimeDir:     runtimeDir,
		sftpInfo:       SFTPEndpointInfo{Enabled: false, Port: 2022},
		sessions:       make(map[string]int64),
		maxUploadBytes: DefaultMaxUploadBytes,
	}
}

// ConfigureSFTPInfo publishes the SFTP endpoint details shown in the UI.
func (s *Server) ConfigureSFTPInfo(info SFTPEndpointInfo) {
	s.sftpInfo = info
}

// SetMediaChangedHook registers the callback run after media is uploaded
// through the web UI (normally: queue a library scan). It is independent of
// SFTP, so uploads air even when SFTP is disabled or failed to start.
func (s *Server) SetMediaChangedHook(onMediaChanged func(stationSlug string)) {
	s.onMediaChanged = onMediaChanged
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/ui/", uiStaticHandler())
	mux.HandleFunc("/public/", s.handlePublicPlayer)
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/setup", s.handleSetupPage)
	mux.HandleFunc("/api/v1/setup/claim", s.handleSetupClaim)
	mux.HandleFunc("/api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("/api/v1/users", s.handleUsers)
	mux.HandleFunc("/api/v1/users/sftp-access", s.handleUserSFTPAccess)
	mux.HandleFunc("/api/v1/stations", s.handleStations)
	mux.HandleFunc("/api/v1/stations/", s.handleStationSubroutes)
	mux.HandleFunc("/api/v1/storage-locations", s.handleStorageLocations)
	mux.HandleFunc("/api/v1/storage-locations/verify", s.handleStorageLocationsVerify)
	mux.HandleFunc("/api/v1/storage-locations/host-commands", s.handleStorageHostCommands)
	mux.HandleFunc("/api/v1/settings/metadata-services", s.handleMetadataServices)
	mux.HandleFunc("/api/v1/ops/import-dry-run", s.handleImportDryRun)
	mux.HandleFunc("/api/v1/system/edge", s.handleEdgeStatus)
	mux.HandleFunc("/", s.handleIndex)
	return s.limitRequests(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"unclaimed": s.store.IsUnclaimed(),
		"sftp":      s.sftpInfo,
	})
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if !s.store.IsUnclaimed() {
		// Setup routes cease to exist once claimed
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Shostakovich Initial Setup</title></head>
<body><h1>Shostakovich One-Time Owner Claim</h1>
<p>Enter the one-time claim token from <code>%s</code> to claim this platform. This page permanently self-destructs after setup.</p>
</body></html>`, s.store.ClaimTokenPath())
}

func (s *Server) handleSetupClaim(w http.ResponseWriter, r *http.Request) {
	if !s.store.IsUnclaimed() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ClaimToken  string `json:"claim_token"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		PublicHost  string `json:"public_host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	codes, err := s.store.ClaimInitialOwner(req.ClaimToken, false, req.Email, req.DisplayName, req.Password, req.PublicHost)
	if errors.Is(err, state.ErrInvalidPublicHost) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"claimed":        true,
		"recovery_codes": codes,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	u, err := s.store.Authenticate(req.Email, req.Password)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
		return
	}

	tokBytes := make([]byte, 32)
	_, _ = rand.Read(tokBytes)
	tok := hex.EncodeToString(tokBytes)

	s.sessionsMu.Lock()
	s.sessions[tok] = u.ID
	s.sessionsMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     "shostakovich_session",
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"user": u.DisplayName, "email": u.Email})
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) bool {
	if s.store.IsUnclaimed() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "platform unclaimed"})
		return false
	}
	c, err := r.Cookie("shostakovich_session")
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return false
	}
	s.sessionsMu.RLock()
	_, ok := s.sessions[c.Value]
	s.sessionsMu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid session"})
		return false
	}
	return true
}

func (s *Server) handleStations(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}

	switch r.Method {
	case http.MethodGet:
		host := s.store.PublicHost()
		stations := s.store.ListStations()
		type stationView struct {
			state.Station
			StreamURLsHTTP  []string `json:"stream_urls_http"`
			StreamURLsHTTPS []string `json:"stream_urls_https"`
		}
		out := make([]stationView, 0, len(stations))
		for _, st := range stations {
			var uHTTP, uHTTPS []string
			for _, m := range st.Mounts {
				clean := m.MountPath
				if len(clean) > 0 && clean[0] == '/' {
					clean = clean[1:]
				}
				uHTTP = append(uHTTP, fmt.Sprintf("http://%s/%s/stream/%s", host, st.Slug, clean))
				uHTTPS = append(uHTTPS, fmt.Sprintf("https://%s/%s/stream/%s", host, st.Slug, clean))
			}
			out = append(out, stationView{
				Station:         st,
				StreamURLsHTTP:  uHTTP,
				StreamURLsHTTPS: uHTTPS,
			})
		}
		writeJSON(w, http.StatusOK, out)

	case http.MethodPost:
		var req struct {
			Slug        string `json:"slug"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Genre       string `json:"genre"`
			Timezone    string `json:"timezone"`
			DSPPreset   string `json:"dsp_preset"`
			EnableHLS   bool   `json:"enable_hls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.CreateStation(state.CreateStationInput{
			Slug:        req.Slug,
			Name:        req.Name,
			Description: req.Description,
			Genre:       req.Genre,
			Timezone:    req.Timezone,
			DSPPreset:   req.DSPPreset,
			EnableHLS:   req.EnableHLS,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		if err := MaterializeStationArtifacts(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, st)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleStationSubroutes(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	// Expected path: /api/v1/stations/<slug>/<action>[/<subaction>]
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/v1/stations/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) < 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	slug, action := parts[0], strings.Join(parts[1:], "/")

	switch action {
	case "library":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cat, err := s.store.ScanStationCatalog(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, cat)

	case "playlists":
		switch r.Method {
		case http.MethodGet:
			st, err := s.store.GetStation(slug)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, st.Playlists)

		case http.MethodPost:
			var pl playlist.Playlist
			if err := json.NewDecoder(r.Body).Decode(&pl); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid playlist JSON"})
				return
			}
			saved, st, err := s.store.UpsertPlaylist(slug, pl)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := MaterializeStationArtifacts(s.store, *st, s.runtimeDir); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			// Best-effort live push over engine.sock (preserves any currently playing album to completion!)
			sockPath := filepath.Join(s.runtimeDir, "stations", st.Slug, "engine.sock")
			snapPath := filepath.Join(s.runtimeDir, "stations", st.Slug, "snapshot.json")
			_ = runner.PushSnapshotOverSocket(sockPath, snapPath)
			writeJSON(w, http.StatusCreated, saved)

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "playlists/delete":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID int64 `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.DeletePlaylist(slug, req.ID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": req.ID})

	case "playlists/toggle":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID        int64 `json:"id"`
			IsEnabled bool  `json:"is_enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		saved, st, err := s.store.SetPlaylistEnabled(slug, req.ID, req.IsEnabled)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, saved)

	case "playlists/add-items":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			PlaylistID int64                    `json:"playlist_id"`
			Scopes     []playlist.PlaylistScope `json:"scopes"`
			TrackPaths []string                 `json:"track_paths"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		saved, st, err := s.store.AddItemsToPlaylist(slug, req.PlaylistID, req.Scopes, req.TrackPaths)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, saved)

	case "queue-next":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ArtistFolder      string `json:"artist_folder"`
			AlbumFolder       string `json:"album_folder"`
			TrackRelativePath string `json:"track_relative_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		unit, err := s.store.BuildManualUnit(slug, req.ArtistFolder, req.AlbumFolder, req.TrackRelativePath)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		sockPath := filepath.Join(s.runtimeDir, "stations", slug, "engine.sock")
		pushedLive := true
		if _, err := runner.CallEngineRPC(sockPath, "engine.queue_next", unit); err != nil {
			pushedLive = false
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"queued_unit": unit,
			"pushed_live": pushedLive,
		})

	case "skip-track":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		sockPath := filepath.Join(s.runtimeDir, "stations", slug, "engine.sock")
		_, err := runner.CallEngineRPC(sockPath, "engine.skip_track", nil)
		writeJSON(w, http.StatusOK, map[string]any{"skipped_track": err == nil})

	case "skip-album", "skip-unit":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		sockPath := filepath.Join(s.runtimeDir, "stations", slug, "engine.sock")
		_, err := runner.CallEngineRPC(sockPath, "engine.skip_unit", nil)
		writeJSON(w, http.StatusOK, map[string]any{"skipped_album": err == nil})

	case "djs":
		switch r.Method {
		case http.MethodGet:
			accts, err := s.store.ListDJAccountsRedacted(slug)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, accts)

		case http.MethodPost:
			var req struct {
				Username    string `json:"username"`
				Password    string `json:"password"`
				DisplayName string `json:"display_name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
				return
			}
			st, err := s.store.UpsertDJAccount(slug, req.Username, req.Password, req.DisplayName)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"username":     req.Username,
				"display_name": req.DisplayName,
			})

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "lua-hooks":
		switch r.Method {
		case http.MethodGet:
			st, err := s.store.GetStation(slug)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, st.LuaHooks)

		case http.MethodPost:
			var req state.LuaHookConfig
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
				return
			}
			// If live engine socket is online, validate in its Lua 5.4 staging VM before saving!
			sockPath := filepath.Join(s.runtimeDir, "stations", slug, "engine.sock")
			if rawResp, rpcErr := runner.CallEngineRPC(sockPath, "engine.validate_lua", []state.LuaHookConfig{req}); rpcErr == nil {
				var check struct {
					Error *struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(rawResp, &check) == nil && check.Error != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": check.Error.Message})
					return
				}
			}
			st, err := s.store.UpsertLuaHook(slug, req.Slot, req.IsEnabled, req.ScriptSource)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, st.LuaHooks)

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "mounts":
		switch r.Method {
		case http.MethodGet:
			st, err := s.store.GetStation(slug)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, st.Mounts)

		case http.MethodPost:
			var req state.MountConfig
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
				return
			}
			if !req.EnableAutoDJ {
				// Default new UI/API mounts to AutoDJ enabled unless explicitly turned off via raw payload.
				req.EnableAutoDJ = true
			}
			st, err := s.store.UpsertMount(slug, req)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, st.Mounts)

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "dsp":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			DSPPreset     string `json:"dsp_preset"`
			ShareEncoders bool   `json:"share_encoders"`
			RecordLiveDJ  bool   `json:"record_live_dj"`
			DJCrossfadeMs uint32 `json:"dj_crossfade_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.UpdateBroadcastSettings(slug, req.DSPPreset, req.ShareEncoders, req.RecordLiveDJ, req.DJCrossfadeMs)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, st)

	case "hls":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			EnableHLS           bool     `json:"enable_hls"`
			HLSSegmentLengthSec uint16   `json:"hls_segment_length_sec"`
			BitratesKbps        []uint32 `json:"bitrates_kbps"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.SetHLSSettings(slug, req.EnableHLS, req.HLSSegmentLengthSec, req.BitratesKbps)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, st)

	case "quarantined-media":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		list, err := s.store.ListFlaggedAndQuarantinedMedia(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)

	case "files/upload":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart form"})
			return
		}
		files := r.MultipartForm.File["files"]
		relPaths := r.MultipartForm.Value["paths"]
		var savedPaths []string
		for idx, fh := range files {
			rel := fh.Filename
			if idx < len(relPaths) && strings.TrimSpace(relPaths[idx]) != "" {
				rel = relPaths[idx]
			}
			f, err := fh.Open()
			if err != nil {
				continue
			}
			saved, saveErr := s.store.SaveUploadedMediaFile(slug, rel, f)
			_ = f.Close()
			if saveErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": saveErr.Error()})
				return
			}
			savedPaths = append(savedPaths, saved)
		}
		if len(savedPaths) > 0 && s.onMediaChanged != nil {
			s.onMediaChanged(slug)
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"uploaded_count": len(savedPaths),
			"paths":          savedPaths,
		})

	case "files/browse":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		listing, err := s.store.BrowseMediaDirectory(slug, r.URL.Query().Get("dir"), r.URL.Query().Get("q"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, listing)

	case "files/mkdir":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			RelativePath string `json:"relative_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		created, err := s.store.CreateMediaFolder(slug, req.RelativePath)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"created": created})

	case "files/rename":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			OldPath string `json:"old_path"`
			NewPath string `json:"new_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.RenameMediaPath(slug, req.OldPath, req.NewPath)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		_ = MaterializeAndPushStation(s.store, *st, s.runtimeDir)
		writeJSON(w, http.StatusOK, map[string]any{"renamed": true, "new_path": req.NewPath})

	case "files/delete":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			RelativePath string `json:"relative_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.DeleteMediaPath(slug, req.RelativePath)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		_ = MaterializeAndPushStation(s.store, *st, s.runtimeDir)
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "relative_path": req.RelativePath})

	case "files/stream":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		absTrack, err := s.store.ResolveStationMediaFile(slug, r.URL.Query().Get("path"))
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		http.ServeFile(w, r, absTrack)

	case "media-metadata":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req state.MediaMetadataInput
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.SetMediaMetadataOverlay(slug, req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		_ = MaterializeAndPushStation(s.store, *st, s.runtimeDir)
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "relative_path": req.RelativePath})

	case "analyze":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st, err := s.store.GetStation(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		tracks, clipped, encrypted, err := RunEngineLibraryAnalysis(s.store, *st, s.runtimeDir, "shostakovich-engine")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"tracks_analyzed": tracks,
			"clipped_tracks":  clipped,
			"encrypted_drm":   encrypted,
		})

	case "waveform":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st, err := s.store.GetStation(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		rel := strings.TrimLeft(strings.ReplaceAll(r.URL.Query().Get("path"), "\\", "/"), "/")
		cleanRel := filepath.Clean(filepath.FromSlash(rel))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid relative track path"})
			return
		}
		fullTrack := filepath.Join(filepath.Clean(st.MediaDir), cleanRel)
		if !strings.HasPrefix(fullTrack, filepath.Clean(st.MediaDir)+string(filepath.Separator)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "path escapes station media directory"})
			return
		}
		out, err := exec.Command("shostakovich-engine", "--waveform", fullTrack, "--buckets", "160").Output()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("waveform extraction failed: %v", err)})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)

	case "media-cues":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			RelativePath    string  `json:"relative_path"`
			CueInFrames48k  *uint64 `json:"cue_in_frames_48k"`
			CueOutFrames48k *uint64 `json:"cue_out_frames_48k"`
			CrossfadeMs     *uint32 `json:"crossfade_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st, err := s.store.SetMediaCueOverlay(slug, req.RelativePath, req.CueInFrames48k, req.CueOutFrames48k, req.CrossfadeMs)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeAndPushStation(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "relative_path": req.RelativePath})

	case "webdj":
		djPort, djUser, djPass, err := s.store.ResolveInternalWebDJCredentials(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		showTitle := r.URL.Query().Get("title")
		addr := fmt.Sprintf("127.0.0.1:%d", djPort)
		if err := RelayBrowserWebDJ(w, r, addr, djUser, djPass, showTitle); err != nil {
			// If upgrade has not occurred yet, emit JSON error
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		}

	case "recordings":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		recs, err := s.store.ListStationRecordings(slug)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, recs)

	case "podcast":
		switch r.Method {
		case http.MethodGet:
			st, err := s.store.GetStation(slug)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"config":   st.PodcastConfig,
				"episodes": st.PodcastEpisodes,
				"rss_url":  fmt.Sprintf("http://%s/%s/podcast.xml", s.store.PublicHost(), st.Slug),
			})

		case http.MethodPost:
			var cfg podcast.Config
			if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
				return
			}
			st, err := s.store.UpdatePodcastConfig(slug, cfg)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := MaterializeStationArtifacts(s.store, *st, s.runtimeDir); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, st.PodcastConfig)

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "podcast/episodes":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			RecordingFilename string `json:"recording_filename"`
			Title             string `json:"title"`
			Description       string `json:"description"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		ep, st, err := s.store.PublishRecordingToPodcast(slug, req.RecordingFilename, req.Title, req.Description)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := MaterializeStationArtifacts(s.store, *st, s.runtimeDir); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, ep)

	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleStorageLocations(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.ListStorageLocations())

	case http.MethodPost:
		var req struct {
			Name         string                `json:"name"`
			Purpose      storage.Purpose       `json:"purpose"`
			Backend      storage.BackendKind   `json:"backend_kind"`
			Access       storage.AccessMode    `json:"access_mode"`
			LocalPath    string                `json:"local_path"`
			HostPathHint string                `json:"host_path_hint"`
			HostOS       storage.HostOS        `json:"host_fs_kind"`
			QuotaBytes   int64                 `json:"quota_bytes"`
			Remote       *storage.RemoteConfig `json:"remote,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		created, err := s.store.CreateStorageLocation(r.Context(), storage.StorageLocation{
			Name:         req.Name,
			Purpose:      req.Purpose,
			Backend:      req.Backend,
			Access:       req.Access,
			LocalPath:    req.LocalPath,
			HostPathHint: req.HostPathHint,
			HostOS:       req.HostOS,
			QuotaBytes:   req.QuotaBytes,
			Remote:       req.Remote,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, created)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleStorageLocationsVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.store.VerifyAllStorageLocations(r.Context()))
}

func (s *Server) handleStorageHostCommands(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req storage.OffJailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"commands": storage.RenderHostSetupCommands(req),
	})
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.ListUsers())

	case http.MethodPost:
		var req struct {
			Email               string   `json:"email"`
			DisplayName         string   `json:"display_name"`
			Password            string   `json:"password"`
			IsPlatformAdmin     bool     `json:"is_platform_admin"`
			CanUseSFTP          bool     `json:"can_use_sftp"`
			AllowedStationSlugs []string `json:"allowed_station_slugs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		u, err := s.store.CreateUser(req.Email, req.DisplayName, req.Password, req.IsPlatformAdmin, req.CanUseSFTP, req.AllowedStationSlugs)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, u)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleUserSFTPAccess(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Email            string `json:"email"`
		CanUseSFTP       bool   `json:"can_use_sftp"`
		SSHAuthorizedKey string `json:"ssh_authorized_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	u, err := s.store.SetUserSFTPAccess(req.Email, req.CanUseSFTP, req.SSHAuthorizedKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleMetadataServices(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.ListMetadataServices())

	case http.MethodPost:
		var req struct {
			ServiceKey       string `json:"service_key"`
			Enabled          bool   `json:"enabled"`
			EndpointURL      string `json:"endpoint_url"`
			ContactUserAgent string `json:"contact_user_agent"`
			APIKey           string `json:"api_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		updated, err := s.store.UpdateMetadataService(req.ServiceKey, req.Enabled, req.EndpointURL, req.ContactUserAgent, req.APIKey)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, updated)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleImportDryRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read body failed"})
		return
	}
	plan, err := ops.DryRunImportStationJSON(raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handlePublicPlayer(w http.ResponseWriter, _ *http.Request) {
	raw, err := embeddedUIFS.ReadFile("ui/public-player.html")
	if err != nil {
		http.Error(w, "public player unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(raw)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if s.store.IsUnclaimed() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	raw, err := embeddedUIFS.ReadFile("ui/index.html")
	if err != nil {
		http.Error(w, "UI asset missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(raw)
}

// MaterializeAndPushStation writes autonomous station artifacts and best-effort pushes
// the updated snapshot over `engine.sock`.
func MaterializeAndPushStation(store *state.Store, st state.Station, runtimeDir string) error {
	if err := MaterializeStationArtifacts(store, st, runtimeDir); err != nil {
		return err
	}
	sockPath := filepath.Join(runtimeDir, "stations", st.Slug, "engine.sock")
	snapPath := filepath.Join(runtimeDir, "stations", st.Slug, "snapshot.json")
	_ = runner.PushSnapshotOverSocket(sockPath, snapPath)
	return nil
}

// RunEngineLibraryAnalysis invokes `shostakovich-engine --analyze-library <mediaDir>`
// to compute ITU-R BS.1770-4 track & album LUFS, 4x inter-sample True Peak, DRM flags,
// and digital clipping flags, then updates `snapshot.json`.
func RunEngineLibraryAnalysis(store *state.Store, st state.Station, runtimeDir, engineBin string) (int, int, int, error) {
	if engineBin == "" {
		engineBin = "shostakovich-engine"
	}
	out, err := exec.Command(engineBin, "--analyze-library", st.MediaDir).Output()
	if err != nil {
		return 0, 0, 0, fmt.Errorf("run %s --analyze-library: %w", engineBin, err)
	}
	tracks, clipped, enc, err := store.ApplyLibraryAnalysisReport(st.Slug, out)
	if err != nil {
		return 0, 0, 0, err
	}
	updated, err := store.GetStation(st.Slug)
	if err == nil {
		_ = MaterializeAndPushStation(store, *updated, runtimeDir)
	}
	return tracks, clipped, enc, nil
}

// materializeLocks serialises MaterializeStationArtifacts per runtime folder
// and station, so HTTP handlers, the job worker and startup never interleave
// writes for the same station.
var materializeLocks sync.Map // key: runtimeDir + "\x00" + slug -> *sync.Mutex

func materializeLock(runtimeDir, slug string) *sync.Mutex {
	mu, _ := materializeLocks.LoadOrStore(runtimeDir+"\x00"+slug, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// MaterializeStationArtifacts writes the station's autonomous snapshot.json,
// loopback icecast.xml, and updated stock nginx configuration into runtimeDir.
//
// The station is re-read from the store once the per-station lock is held,
// so when two callers race the files always end up reflecting the latest
// stored state rather than whichever caller's copy happened to write last.
func MaterializeStationArtifacts(store *state.Store, st state.Station, runtimeDir string) error {
	mu := materializeLock(runtimeDir, st.Slug)
	mu.Lock()
	defer mu.Unlock()
	if fresh, err := store.GetStation(st.Slug); err == nil {
		st = *fresh
	}

	stDir := filepath.Join(runtimeDir, "stations", st.Slug)
	for _, sub := range []string{"icecast-logs", "icecast-web", "icecast-admin", "public", "hls"} {
		if err := os.MkdirAll(filepath.Join(stDir, sub), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", sub, err)
		}
	}
	snap := store.BuildEngineSnapshot(st)
	snapBytes, err := json.MarshalIndent(&snap, "", "  ")
	if err != nil {
		return err
	}
	if err := edge.WriteAtomicFile(filepath.Join(stDir, "snapshot.json"), snapBytes, 0o640); err != nil {
		return fmt.Errorf("write snapshot.json: %w", err)
	}

	iceXML := edge.RenderIcecastXML(st, store.PublicHost(), stDir)
	if err := edge.WriteAtomicFile(filepath.Join(stDir, "icecast.xml"), []byte(iceXML), 0o600); err != nil {
		return fmt.Errorf("write icecast.xml: %w", err)
	}

	rssXML := podcast.RenderRSS(st.PodcastConfig, st.PodcastEpisodes, store.PublicHost(), st.Slug, false)
	if err := edge.WriteAtomicFile(filepath.Join(stDir, "public", "podcast.xml"), []byte(rssXML), 0o644); err != nil {
		return fmt.Errorf("write podcast.xml: %w", err)
	}

	ngxConf, err := edge.RenderNginxConfig(edge.NginxPlatformInput{
		PublicHost: store.PublicHost(),
		RuntimeDir: runtimeDir,
		Stations:   store.ListStations(),
	})
	if err != nil {
		return err
	}
	if err := edge.WriteAtomicFile(filepath.Join(runtimeDir, "nginx", edge.CandidateConfName), []byte(ngxConf), 0o644); err != nil {
		return fmt.Errorf("write nginx conf: %w", err)
	}
	// Ask the root-owned shostakovich-nginx-reload service to install and
	// reload it; the outcome appears in <runtime>/nginx/reload.status.
	if err := edge.RequestNginxReload(runtimeDir); err != nil {
		return fmt.Errorf("request nginx reload: %w", err)
	}
	return nil
}

// handleEdgeStatus reports the outcome of the last nginx reload, so the UI
// can show whether new stations are actually being served.
func (s *Server) handleEdgeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.requireSession(w, r) {
		return
	}
	st := edge.ReadReloadStatus(s.runtimeDir)
	if st == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"nginx_reload": nil,
			"hint":         "no reload has completed yet; check that the shostakovich nginx reload service is running",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nginx_reload": st})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
