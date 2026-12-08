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
	"path/filepath"
	"sync"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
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
