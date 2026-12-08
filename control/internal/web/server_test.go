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

	// 7. Configure Live DJ account, Lua 5.4 hook slot, DSP/share_encoders, and BS.1770 loudness + clipped quarantine
	doAuthedPost := func(path string, payload any, wantStatus int) {
		b, _ := json.Marshal(payload)
		r, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != wantStatus {
			t.Fatalf("POST %s returned %d, want %d", path, res.StatusCode, wantStatus)
		}
	}

	doAuthedPost("/api/v1/stations/leningrad/djs", map[string]any{
		"username":     "anne_live",
		"password":     "Mahler-Symphony-9",
		"display_name": "DJ Anne",
	}, http.StatusCreated)

	doAuthedPost("/api/v1/stations/leningrad/lua-hooks", map[string]any{
		"slot":          "top",
		"is_enabled":    true,
		"script_source": `shostakovich.log("station ready")`,
	}, http.StatusCreated)

	doAuthedPost("/api/v1/stations/leningrad/dsp", map[string]any{
		"dsp_preset":      "general_radio",
		"share_encoders":  true,
		"record_live_dj":  true,
		"dj_crossfade_ms": 1500,
	}, http.StatusOK)

	// Verify live HLS stream ON/OFF toggle & variant ladder update
	doAuthedPost("/api/v1/stations/leningrad/hls", map[string]any{
		"enable_hls":             false,
		"hls_segment_length_sec": 4,
	}, http.StatusOK)
	if stAfterOff, _ := st.GetStation("leningrad"); stAfterOff.EnableHLS {
		t.Fatal("expected EnableHLS=false after toggling HLS off")
	}
	doAuthedPost("/api/v1/stations/leningrad/hls", map[string]any{
		"enable_hls":             true,
		"hls_segment_length_sec": 4,
		"bitrates_kbps":          []uint32{256, 128},
	}, http.StatusOK)
	if stAfterOn, _ := st.GetStation("leningrad"); !stAfterOn.EnableHLS || len(stAfterOn.HLSVariants) != 2 {
		t.Fatalf("expected EnableHLS=true with 2 HLS variants after toggling HLS on, got %+v", stAfterOn)
	}

	// Simulate BS.1770 engine report flagging Queen/Innuendo as clipped
	_, clippedN, _, err := st.ApplyLibraryAnalysisReport("leningrad", []byte(`{
		"albums": [
			{
				"relative_dir": "Verdi/Aida",
				"album_integrated_lufs": -19.4,
				"tracks": [
					{"relative_path": "Verdi/Aida/1-01 Prelude.flac", "integrated_lufs": -24.1, "true_peak_dbfs": -3.2, "duration_frames_48k": 480000, "is_clipped": false, "is_encrypted": false}
				]
			},
			{
				"relative_dir": "Queen/Innuendo",
				"album_integrated_lufs": -9.2,
				"tracks": [
					{"relative_path": "Queen/Innuendo/01 - Innuendo.flac", "integrated_lufs": -9.2, "true_peak_dbfs": 0.4, "duration_frames_48k": 480000, "is_clipped": true, "is_encrypted": false}
				]
			}
		]
	}`))
	if err != nil || clippedN != 1 {
		t.Fatalf("ApplyLibraryAnalysisReport failed: clipped=%d err=%v", clippedN, err)
	}

	qReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/stations/leningrad/quarantined-media", nil)
	for _, c := range cookies {
		qReq.AddCookie(c)
	}
	qResp, err := http.DefaultClient.Do(qReq)
	if err != nil {
		t.Fatal(err)
	}
	var flagged []state.MediaAnalysisEntry
	_ = json.NewDecoder(qResp.Body).Decode(&flagged)
	qResp.Body.Close()
	if len(flagged) != 1 || !flagged[0].IsClipped || flagged[0].RelativePath != "Queen/Innuendo/01 - Innuendo.flac" {
		t.Fatalf("expected clipped track on review list, got %+v", flagged)
	}

	// 8. Verify self-hosted zero-CDN Vue 3 UI & Public Player assets serve cleanly
	for _, assetPath := range []string{"/", "/ui/app.js", "/ui/vendor/vue.esm-browser.prod.js", "/public/leningrad"} {
		aResp, err := http.Get(ts.URL + assetPath)
		if err != nil {
			t.Fatal(err)
		}
		aResp.Body.Close()
		if aResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK for embedded UI asset %s, got %d", assetPath, aResp.StatusCode)
		}
	}

	// 9. Verify unified-user SFTP toggle (`can_use_sftp`) gates SFTP access on normal user accounts
	if _, err := st.AuthenticateSFTPPassword("anne@skydancer.net", "Symphony-No-5-In-D-Minor"); err != state.ErrSFTPDisabled {
		t.Fatalf("expected SFTP login to be rejected when can_use_sftp=false, got err=%v", err)
	}
	doAuthedPost("/api/v1/users/sftp-access", map[string]any{
		"email":        "anne@skydancer.net",
		"can_use_sftp": true,
	}, http.StatusOK)

	grant, err := st.AuthenticateSFTPPassword("anne@skydancer.net", "Symphony-No-5-In-D-Minor")
	if err != nil || grant.Mounts["leningrad"].StationSlug != "leningrad" {
		t.Fatalf("expected unified SFTP grant with /leningrad/ virtual mount after toggle ON, got grant=%+v err=%v", grant, err)
	}

	doAuthedPost("/api/v1/users/sftp-access", map[string]any{
		"email":        "anne@skydancer.net",
		"can_use_sftp": false,
	}, http.StatusOK)
	if _, err := st.AuthenticateSFTPPassword("anne@skydancer.net", "Symphony-No-5-In-D-Minor"); err != state.ErrSFTPDisabled {
		t.Fatalf("expected immediate SFTP revocation when can_use_sftp toggled back to false, got err=%v", err)
	}

	// 10. Verify sample-accurate cue points, random_tracks playlist alias, and recorded-broadcast RSS 2.0 publishing
	doAuthedPost("/api/v1/stations/leningrad/media-cues", map[string]any{
		"relative_path":      "Queen/Innuendo/01 - Innuendo.flac",
		"cue_in_frames_48k":  48000,
		"cue_out_frames_48k": 240000,
		"crossfade_ms":       1500,
	}, http.StatusOK)

	doAuthedPost("/api/v1/stations/leningrad/playlists", map[string]any{
		"name":       "Random Singles",
		"is_enabled": true,
		"play_mode":  "random_tracks",
		"priority":   5,
		"weight":     10,
	}, http.StatusCreated)

	// 10b. Verify Media Library operations (mkdir, metadata override, curated playlist add-items, toggle, delete)
	doAuthedPost("/api/v1/stations/leningrad/files/mkdir", map[string]any{
		"relative_path": "Shostakovich/Quartets",
	}, http.StatusCreated)
	bReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/stations/leningrad/files/browse?dir=Shostakovich", nil)
	for _, c := range cookies {
		bReq.AddCookie(c)
	}
	bResp, err := http.DefaultClient.Do(bReq)
	if err != nil {
		t.Fatal(err)
	}
	var listing state.MediaDirectoryListing
	_ = json.NewDecoder(bResp.Body).Decode(&listing)
	bResp.Body.Close()
	if bResp.StatusCode != http.StatusOK || len(listing.Folders) != 1 || listing.Folders[0].Name != "Quartets" {
		t.Fatalf("expected files/browse to return empty created folder Quartets, status=%d listing=%+v", bResp.StatusCode, listing)
	}
	doAuthedPost("/api/v1/stations/leningrad/media-metadata", map[string]any{
		"relative_path": "Queen/Innuendo/01 - Innuendo.flac",
		"title":         "Innuendo (Remastered)",
		"artist":        "Queen",
		"album":         "Innuendo",
	}, http.StatusOK)
	curStation, err := st.GetStation("leningrad")
	if err != nil {
		t.Fatal(err)
	}
	var randomSinglesID int64
	for _, p := range curStation.Playlists {
		if p.Name == "Random Singles" {
			randomSinglesID = p.ID
		}
	}
	if randomSinglesID == 0 {
		t.Fatalf("expected Random Singles playlist in %+v", curStation.Playlists)
	}
	doAuthedPost("/api/v1/stations/leningrad/playlists/add-items", map[string]any{
		"playlist_id": randomSinglesID,
		"track_paths": []string{"Queen/Innuendo/01 - Innuendo.flac"},
	}, http.StatusOK)
	doAuthedPost("/api/v1/stations/leningrad/playlists/toggle", map[string]any{
		"id":         randomSinglesID,
		"is_enabled": false,
	}, http.StatusOK)
	doAuthedPost("/api/v1/stations/leningrad/playlists/delete", map[string]any{
		"id": randomSinglesID,
	}, http.StatusOK)

	// Stage a recorded live broadcast MP3 in RecordingsDir and publish it to the station's RSS 2.0 podcast feed
	updatedStation, _ := st.GetStation("leningrad")
	_ = os.WriteFile(filepath.Join(updatedStation.RecordingsDir, "live-1796700000-anne.mp3"), []byte("recorded-mp3-data"), 0o640)
	doAuthedPost("/api/v1/stations/leningrad/podcast/episodes", map[string]any{
		"recording_filename": "live-1796700000-anne.mp3",
		"title":              "Evening Shostakovich Live",
		"description":        "Complete recorded broadcast",
	}, http.StatusCreated)

	rssBytes, err := os.ReadFile(filepath.Join(runDir, "stations/leningrad/public/podcast.xml"))
	if err != nil || !strings.Contains(string(rssBytes), "Evening Shostakovich Live") {
		t.Fatalf("expected materialized podcast.xml containing published episode, err=%v xml=%s", err, string(rssBytes))
	}
}
