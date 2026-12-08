// SPDX-License-Identifier: GPL-3.0-only

// Package web implements the loopback-only HTTP management server and REST API.
// Setup endpoints (/setup and /api/v1/setup/claim) return 404 Not Found permanently
// once the first platform owner has been claimed.
package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
	"github.com/anne-skydancer/shostakovich/control/internal/runner"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
)

type Server struct {
	store      *state.Store
	runtimeDir string
	sessionsMu sync.RWMutex
	sessions   map[string]int64 // session token -> user ID
}

func NewServer(store *state.Store, runtimeDir string) *Server {
	return &Server{
		store:      store,
		runtimeDir: runtimeDir,
		sessions:   make(map[string]int64),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/setup", s.handleSetupPage)
	mux.HandleFunc("/api/v1/setup/claim", s.handleSetupClaim)
	mux.HandleFunc("/api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("/api/v1/stations", s.handleStations)
	mux.HandleFunc("/api/v1/stations/", s.handleStationSubroutes)
	mux.HandleFunc("/api/v1/storage-locations", s.handleStorageLocations)
	mux.HandleFunc("/api/v1/storage-locations/verify", s.handleStorageLocationsVerify)
	mux.HandleFunc("/api/v1/storage-locations/host-commands", s.handleStorageHostCommands)
	mux.HandleFunc("/api/v1/settings/metadata-services", s.handleMetadataServices)
	mux.HandleFunc("/", s.handleIndex)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"unclaimed": s.store.IsUnclaimed(),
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
	// Expected path: /api/v1/stations/<slug>/<action>
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/v1/stations/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	slug, action := parts[0], parts[1]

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

func (s *Server) handleMetadataServices(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.store.ListMetadataServices())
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Shostakovich</title></head>
<body><h1>Shostakovich Broadcast Control Plane</h1><p>Platform status: OWNED (setup disarmed).</p></body></html>`)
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

// MaterializeStationArtifacts writes the station's autonomous snapshot.json,
// loopback icecast.xml, and updated stock nginx configuration into runtimeDir.
func MaterializeStationArtifacts(store *state.Store, st state.Station, runtimeDir string) error {
	stDir := filepath.Join(runtimeDir, "stations", st.Slug)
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

	ngxConf, err := edge.RenderNginxConfig(edge.NginxPlatformInput{
		PublicHost: store.PublicHost(),
		RuntimeDir: runtimeDir,
		Stations:   store.ListStations(),
	})
	if err != nil {
		return err
	}
	if err := edge.WriteAtomicFile(filepath.Join(runtimeDir, "nginx", "shostakovich.conf"), []byte(ngxConf), 0o644); err != nil {
		return fmt.Errorf("write nginx conf: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
