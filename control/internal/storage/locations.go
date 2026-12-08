// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const mountSentinelFilename = ".shostakovich-sentinel"

var (
	ErrMountSentinelMissing = errors.New("storage: mount sentinel missing or mismatched; mount appears unmounted (entering UNAVAILABLE to protect catalog)")
	ErrReadOnlyMountEmpty   = errors.New("storage: read-only external library mountpoint is empty/unreachable (entering UNAVAILABLE to protect catalog)")
)

type Purpose string

const (
	PurposeMedia      Purpose = "media"
	PurposeRecordings Purpose = "recordings"
	PurposePodcasts   Purpose = "podcasts"
	PurposeBackups    Purpose = "backups"
)

type BackendKind string

const (
	BackendInJail       BackendKind = "in_jail"
	BackendOffJailLocal BackendKind = "off_jail_local"
	BackendSFTP         BackendKind = "sftp"
	BackendWebDAV       BackendKind = "webdav"
)

type HealthState string

const (
	HealthHealthy     HealthState = "healthy"
	HealthUnavailable HealthState = "unavailable"
	HealthDegraded    HealthState = "degraded"
)

// RemoteConfig holds connection settings for SFTP or WebDAV storage locations.
// Credentials are persisted mode-0600 / encrypted at rest and redacted from API responses.
type RemoteConfig struct {
	EndpointOrHost        string `json:"endpoint_or_host"`
	Port                  int    `json:"port,omitempty"`
	Username              string `json:"username,omitempty"`
	Password              string `json:"password,omitempty"`
	PrivateKeyPEM         string `json:"private_key_pem,omitempty"`
	HostKeyAuthorizedLine string `json:"host_key_authorized_line,omitempty"`
	AllowInsecureHostKey  bool   `json:"allow_insecure_host_key,omitempty"`
	RemoteBasePath        string `json:"remote_base_path,omitempty"`
}

// StorageLocation represents a named media, recordings, podcasts, or backups location.
type StorageLocation struct {
	ID               int64         `json:"id"`
	Name             string        `json:"name"`
	Purpose          Purpose       `json:"purpose"`
	Backend          BackendKind   `json:"backend_kind"`
	Access           AccessMode    `json:"access_mode"`
	LocalPath        string        `json:"local_path"`
	HostPathHint     string        `json:"host_path_hint,omitempty"`
	HostOS           HostOS        `json:"host_fs_kind,omitempty"`
	SentinelUUID     string        `json:"mount_sentinel_uuid"`
	QuotaBytes       int64         `json:"quota_bytes"`
	Health           HealthState   `json:"health_state"`
	LastError        string        `json:"last_error,omitempty"`
	LastVerifiedAt   *time.Time    `json:"last_verified_at,omitempty"`
	Remote           *RemoteConfig `json:"-"`
	HasRemoteSecrets bool          `json:"has_remote_secrets,omitempty"`
	CreatedAt        time.Time     `json:"created_at"`
}

// RemoteObject describes one remote file discovered on SFTP or WebDAV storage.
type RemoteObject struct {
	RelativePath string
	SizeBytes    int64
	ModTime      time.Time
}

// RemoteBackend abstracts SFTP and WebDAV remote storage clients for verification,
// tree listing, lookahead caching, and asynchronous recording upload.
type RemoteBackend interface {
	VerifyConnection(ctx context.Context) error
	ListFiles(ctx context.Context) ([]RemoteObject, error)
	Download(ctx context.Context, remoteRelPath string, dst io.Writer) (int64, error)
	Upload(ctx context.Context, remoteRelPath string, src io.Reader) error
}

// NewRandomUUIDv4 generates a standard RFC 4122 UUIDv4 string using crypto/rand.
func NewRandomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	), nil
}

// InitializeLocation prepares a newly configured StorageLocation (creating its mount
// sentinel for writable local mounts, verifying read-only host library presence, or
// testing SFTP/WebDAV connectivity before saving).
func InitializeLocation(ctx context.Context, loc *StorageLocation) error {
	if loc.SentinelUUID == "" {
		uuid, err := NewRandomUUIDv4()
		if err != nil {
			return err
		}
		loc.SentinelUUID = uuid
	}
	if loc.Access == "" {
		loc.Access = AccessManaged
	}

	switch loc.Backend {
	case BackendInJail, BackendOffJailLocal:
		if loc.Backend == BackendInJail && loc.Access != AccessExistingReadOnly {
			if err := os.MkdirAll(loc.LocalPath, 0o750); err != nil {
				return fmt.Errorf("mkdir local storage %s: %w", loc.LocalPath, err)
			}
		}
		info, err := os.Stat(loc.LocalPath)
		if err != nil || !info.IsDir() {
			loc.markUnavailable(fmt.Sprintf("directory %s does not exist inside jail/chroot", loc.LocalPath))
			return fmt.Errorf("stat %s: directory missing", loc.LocalPath)
		}

		if loc.Access == AccessExistingReadOnly {
			// Never write into an operator's read-only host music library!
			entries, err := os.ReadDir(loc.LocalPath)
			if err != nil || len(entries) == 0 {
				loc.markUnavailable(ErrReadOnlyMountEmpty.Error())
				return ErrReadOnlyMountEmpty
			}
		} else {
			sentinelPath := filepath.Join(loc.LocalPath, mountSentinelFilename)
			if existing, err := os.ReadFile(sentinelPath); err == nil && len(strings.TrimSpace(string(existing))) >= 16 {
				loc.SentinelUUID = strings.TrimSpace(string(existing))
			} else {
				if err := os.WriteFile(sentinelPath, []byte(loc.SentinelUUID+"\n"), 0o640); err != nil {
					loc.markUnavailable(fmt.Sprintf("write sentinel failed (check host ownership/permissions): %v", err))
					return fmt.Errorf("write mount sentinel: %w", err)
				}
			}
		}

	case BackendSFTP, BackendWebDAV:
		if loc.LocalPath != "" {
			if err := os.MkdirAll(loc.LocalPath, 0o750); err != nil {
				return fmt.Errorf("mkdir local lookahead cache %s: %w", loc.LocalPath, err)
			}
		}
		client, err := OpenRemoteBackend(*loc)
		if err != nil {
			loc.markUnavailable(err.Error())
			return err
		}
		if err := client.VerifyConnection(ctx); err != nil {
			loc.markUnavailable(err.Error())
			return err
		}

	default:
		return fmt.Errorf("storage: unknown backend_kind %q", loc.Backend)
	}

	now := time.Now().UTC()
	loc.Health = HealthHealthy
	loc.LastError = ""
	loc.LastVerifiedAt = &now
	return nil
}

// VerifyLocation checks whether an already-registered StorageLocation is currently mounted
// and reachable. If a host ZFS dataset or nullfs/bind mount was unmounted, VerifyLocation
// transitions Health to HealthUnavailable and returns ErrMountSentinelMissing so scanning
// halts immediately and zero database records are ever purged.
func VerifyLocation(ctx context.Context, loc *StorageLocation) error {
	switch loc.Backend {
	case BackendInJail, BackendOffJailLocal:
		info, err := os.Stat(loc.LocalPath)
		if err != nil || !info.IsDir() {
			loc.markUnavailable("storage directory missing or unreachable")
			return ErrMountSentinelMissing
		}
		if loc.Access == AccessExistingReadOnly {
			entries, err := os.ReadDir(loc.LocalPath)
			if err != nil || len(entries) == 0 {
				loc.markUnavailable(ErrReadOnlyMountEmpty.Error())
				return ErrReadOnlyMountEmpty
			}
		} else {
			raw, err := os.ReadFile(filepath.Join(loc.LocalPath, mountSentinelFilename))
			if err != nil || strings.TrimSpace(string(raw)) != loc.SentinelUUID {
				loc.markUnavailable(ErrMountSentinelMissing.Error())
				return ErrMountSentinelMissing
			}
		}

	case BackendSFTP, BackendWebDAV:
		client, err := OpenRemoteBackend(*loc)
		if err != nil {
			loc.markUnavailable(err.Error())
			return err
		}
		if err := client.VerifyConnection(ctx); err != nil {
			loc.markUnavailable(err.Error())
			return err
		}

	default:
		return fmt.Errorf("storage: unknown backend_kind %q", loc.Backend)
	}

	now := time.Now().UTC()
	loc.Health = HealthHealthy
	loc.LastError = ""
	loc.LastVerifiedAt = &now
	return nil
}

// OpenRemoteBackend constructs the SFTP or WebDAV RemoteBackend for loc.
func OpenRemoteBackend(loc StorageLocation) (RemoteBackend, error) {
	if loc.Remote == nil {
		return nil, errors.New("storage: remote configuration missing")
	}
	switch loc.Backend {
	case BackendWebDAV:
		return NewWebDAVClient(*loc.Remote)
	case BackendSFTP:
		return NewSFTPClient(*loc.Remote)
	default:
		return nil, fmt.Errorf("storage: backend %q is local, not remote", loc.Backend)
	}
}

func (loc *StorageLocation) markUnavailable(reason string) {
	now := time.Now().UTC()
	loc.Health = HealthUnavailable
	loc.LastError = reason
	loc.LastVerifiedAt = &now
}
