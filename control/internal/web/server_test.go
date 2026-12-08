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
}
