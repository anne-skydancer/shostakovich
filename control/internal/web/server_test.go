// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
)

func TestEndToEndSetupDisarmLoginAndStationCreation(t *testing.T) {
	dataDir := t.TempDir()
	runDir := t.TempDir()

	st, err := state.Open(dataDir, "stream.skydancer.net")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, runDir)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Before claim, /setup returns 200
	resp, err := http.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected /setup 200 while unclaimed, got %d", resp.StatusCode)
	}

	// 2. Claim initial owner using host claim.token
	tok, _ := os.ReadFile(st.ClaimTokenPath())
	claimBody, _ := json.Marshal(map[string]string{
		"claim_token":  strings.TrimSpace(string(tok)),
		"email":        "anne@skydancer.net",
		"display_name": "Anne",
		"password":     "Symphony-No-5-In-D-Minor",
		"public_host":  "stream.skydancer.net",
	})
	claimResp, err := http.Post(ts.URL+"/api/v1/setup/claim", "application/json", bytes.NewReader(claimBody))
	if err != nil {
		t.Fatal(err)
	}
	claimResp.Body.Close()
	if claimResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created on claim, got %d", claimResp.StatusCode)
	}

	// 3. Immediately after claim, /setup and /api/v1/setup/claim MUST return 404 Not Found
	afterResp, err := http.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatal(err)
	}
	afterResp.Body.Close()
	if afterResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected /setup 404 after claim, got %d", afterResp.StatusCode)
	}

	// 4. Login and create a station
	loginBody, _ := json.Marshal(map[string]string{
		"email":    "anne@skydancer.net",
		"password": "Symphony-No-5-In-D-Minor",
	})
	loginResp, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatal(err)
	}
	cookies := loginResp.Cookies()
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("login failed: status=%d cookies=%d", loginResp.StatusCode, len(cookies))
	}

	createBody, _ := json.Marshal(map[string]any{
		"slug":       "leningrad",
		"name":       "Leningrad Classical",
		"dsp_preset": "classical",
		"enable_hls": true,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/stations", bytes.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	createResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create station failed: %d", createResp.StatusCode)
	}

	// 5. Verify autonomous snapshot.json, icecast.xml, and portless nginx conf materialized
	for _, rel := range []string{
		"stations/leningrad/snapshot.json",
		"stations/leningrad/icecast.xml",
		"nginx/shostakovich.conf",
	} {
		if _, err := os.Stat(filepath.Join(runDir, rel)); err != nil {
			t.Fatalf("missing materialized artifact %s: %v", rel, err)
		}
	}

	// 6. Populate Storage -> Artist -> Album Folder -> Multi-Disc Tracks and configure an Album-Shuffle playlist
	stationObj, err := st.GetStation("leningrad")
	if err != nil {
		t.Fatal(err)
	}
	aidaDir := filepath.Join(stationObj.MediaDir, "Verdi", "Aida")
	queenDir := filepath.Join(stationObj.MediaDir, "Queen", "Innuendo")
	if err := os.MkdirAll(aidaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(queenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"2-01 O patria mia.flac", "1 - 02 Celeste Aida.flac", "1-01 Prelude.flac"} {
		_ = os.WriteFile(filepath.Join(aidaDir, f), []byte("stub"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(queenDir, "01 - Innuendo.flac"), []byte("stub"), 0o644)

	plBody, _ := json.Marshal(map[string]any{
		"name":                      "All-Verdi Opera Special",
		"is_enabled":                true,
		"play_mode":                 "album_shuffle",
		"priority":                  30,
		"weight":                    10,
		"inter_album_pause_ms":      3000,
		"avoid_same_album_minutes":  720,
		"avoid_same_artist_minutes": 0,
		"scopes": []map[string]any{
			{"artist_folder": "Verdi"},
		},
	})
	plReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/stations/leningrad/playlists", bytes.NewReader(plBody))
	plReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		plReq.AddCookie(c)
	}
	plResp, err := http.DefaultClient.Do(plReq)
	if err != nil {
		t.Fatal(err)
	}
	plResp.Body.Close()
	if plResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created for playlist upsert, got %d", plResp.StatusCode)
	}

	snapRaw, err := os.ReadFile(filepath.Join(runDir, "stations/leningrad/snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap state.EngineSnapshot
	if err := json.Unmarshal(snapRaw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Units) == 0 || snap.Units[0].PlaylistName != "All-Verdi Opera Special" || snap.Units[0].Kind != "album" {
		t.Fatalf("expected top planned BroadcastUnit from All-Verdi Opera Special, got %+v", snap.Units)
	}
	if len(snap.Units[0].Tracks) != 3 ||
		snap.Units[0].Tracks[0].Title != "Prelude" ||
		snap.Units[0].Tracks[1].Title != "Celeste Aida" ||
		snap.Units[0].Tracks[2].Title != "O patria mia" {
		t.Fatalf("expected Aida multi-disc tracks in strict Disc 1 -> Disc 2 order, got %+v", snap.Units[0].Tracks)
	}
}
