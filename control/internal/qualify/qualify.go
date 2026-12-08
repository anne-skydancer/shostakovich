// SPDX-License-Identifier: GPL-3.0-only

// Package qualify implements the Phase 6 live multi-daemon end-to-end qualification
// and burn-in harness for Shostakovich. It boots real control-plane HTTP & unified SFTP
// servers, spawns real `shostakovich-engine` (plus stock `icecast` and `nginx` when
// available on the system, or lightweight in-process loopback stand-ins otherwise),
// and verifies:
//  1. One-time UNCLAIMED -> OWNED claim and permanent OWNED.lock setup disarm.
//  2. Station creation with dual MP3 encoder mounts (`mp3lame_rs` + `rusty_mp3`) & `oxivorbis`.
//  3. Unified-account SFTP (`can_use_sftp` toggle) multi-movement album upload & BS.1770-4 scan.
//  4. Live portless HTTP streaming (`/verdi/stream/classical.mp3`, `/verdi/stream/general.mp3`,
//     `/verdi/stream/radio.ogg`) and `/verdi/nowplaying.json` through the edge proxy.
//  5. Mid-opera engine crash (`SIGKILL`) and seamless `cursor.json` resume.
//  6. Live WebDJ RFC 6455 WebSocket PCM broadcast takeover + MP3 recording + RSS 2.0 podcast delivery.
package qualify

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/anne-skydancer/shostakovich/control/internal/edge"
	"github.com/anne-skydancer/shostakovich/control/internal/runner"
	"github.com/anne-skydancer/shostakovich/control/internal/sftpd"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/web"
)

// Options configures binary paths and working directory for a live qualification run.
type Options struct {
	WorkDir    string // Optional; temporary directory created & cleaned automatically when empty
	EngineBin  string // Path to `shostakovich-engine`
	IcecastBin string // Optional path to `icecast` (auto-detected from PATH if empty)
	NginxBin   string // Optional path to `nginx` (auto-detected from PATH if empty)
}

// Report summarizes each verified milestone of the end-to-end qualification run.
type Report struct {
	UsedRealIcecast       bool     `json:"used_real_icecast"`
	UsedRealNginx         bool     `json:"used_real_nginx"`
	ClaimDisarmedVerified bool     `json:"claim_disarmed_verified"`
	SFTPUploadedTracks    int      `json:"sftp_uploaded_tracks"`
	BS1770AnalyzedTracks  int      `json:"bs1770_analyzed_tracks"`
	ClassicalMP3Bytes     int      `json:"classical_mp3_bytes"`
	GeneralMP3Bytes       int      `json:"general_mp3_bytes"`
	OggVorbisBytes        int      `json:"ogg_vorbis_bytes"`
	MidAlbumCrashResumed  bool     `json:"mid_album_crash_resumed"`
	WebDJRecordedFile     string   `json:"webdj_recorded_file"`
	PodcastRSSVerified    bool     `json:"podcast_rss_verified"`
	StepsCompleted        []string `json:"steps_completed"`
}

// ResolveEngineBinary locates `shostakovich-engine` from an explicit path, `SHOSTAKOVICH_ENGINE_BIN`,
// `PATH`, or local Cargo build output (`../engine/target/{release,debug}/shostakovich-engine`).
func ResolveEngineBinary(explicit string) (string, error) {
	candidates := []string{
		explicit,
		os.Getenv("SHOSTAKOVICH_ENGINE_BIN"),
	}
	for _, c := range candidates {
		if c != "" {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return filepath.Abs(c)
			}
		}
	}
	if p, err := exec.LookPath("shostakovich-engine"); err == nil {
		return p, nil
	}
	// Check relative workspace Cargo output paths (including FreeBSD Poudriere WRKDIR).
	relCandidates := []string{
		"../../engine/target/release/shostakovich-engine",
		"../../engine/target/debug/shostakovich-engine",
		"../../../engine/target/release/shostakovich-engine",
		"../../../engine/target/debug/shostakovich-engine",
		"../../../../target/release/shostakovich-engine",
		"../../../target/release/shostakovich-engine",
	}
	for _, rc := range relCandidates {
		for _, suffix := range []string{"", ".exe"} {
			if st, err := os.Stat(rc + suffix); err == nil && !st.IsDir() {
				return filepath.Abs(rc + suffix)
			}
		}
	}
	return "", errors.New("qualify: shostakovich-engine binary not found (set --engine-bin or SHOSTAKOVICH_ENGINE_BIN)")
}

func allocLoopbackPort() (uint16, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port), nil
}

// Run executes the complete multi-daemon Shostakovich Phase 6 qualification suite.
func Run(parentCtx context.Context, opts Options) (*Report, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 45*time.Second)
	defer cancel()

	engineBin, err := ResolveEngineBinary(opts.EngineBin)
	if err != nil {
		return nil, err
	}

	icecastBin := opts.IcecastBin
	if icecastBin == "" {
		if p, lookErr := exec.LookPath("icecast"); lookErr == nil {
			icecastBin = p
		}
	}
	nginxBin := opts.NginxBin
	if nginxBin == "" {
		if p, lookErr := exec.LookPath("nginx"); lookErr == nil {
			nginxBin = p
		}
	}

	workDir := opts.WorkDir
	cleanupDir := false
	if workDir == "" {
		baseTmp := ""
		if st, stErr := os.Stat("/tmp"); stErr == nil && st.IsDir() {
			// Keep Unix Domain Socket paths (`.../run/stations/verdi/engine.sock`) well under FreeBSD's 104-byte SUN_LEN limit.
			baseTmp = "/tmp"
		}
		tmp, tmpErr := os.MkdirTemp(baseTmp, "shq-*")
		if tmpErr != nil {
			return nil, tmpErr
		}
		workDir = tmp
		cleanupDir = true
	}
	if cleanupDir {
		defer os.RemoveAll(workDir)
	}

	dataDir := filepath.Join(workDir, "data")
	runtimeDir := filepath.Join(workDir, "run")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return nil, err
	}

	rep := &Report{}

	// -------------------------------------------------------------------------
	// Stage 1: Boot Control Plane & Verify One-Time Claim + Permanent Disarm
	// -------------------------------------------------------------------------
	store, err := state.Open(dataDir, "127.0.0.1")
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	rawClaimTok, err := os.ReadFile(store.ClaimTokenPath())
	if err != nil {
		return nil, fmt.Errorf("read claim.token: %w", err)
	}
	claimTok := strings.TrimSpace(string(rawClaimTok))
	if claimTok == "" {
		return nil, errors.New("expected initial claim token in UNCLAIMED state")
	}

	controlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer controlLn.Close()
	controlAddr := controlLn.Addr().String()
	controlURL := "http://" + controlAddr

	webSrv := web.NewServer(store, runtimeDir)
	httpServer := &http.Server{Handler: webSrv.Handler()}
	go func() { _ = httpServer.Serve(controlLn) }()
	defer func() { _ = httpServer.Close() }()

	const ownerEmail = "anne@skydancer.local"
	const ownerPass = "SymphonyNo5InDMinor!"

	status, _, err := postJSON(controlURL+"/api/v1/setup/claim", nil, map[string]string{
		"claim_token":  claimTok,
		"email":        ownerEmail,
		"display_name": "Anne Skydancer",
		"password":     ownerPass,
		"public_host":  "127.0.0.1",
	})
	if err != nil || status != http.StatusCreated {
		return nil, fmt.Errorf("initial setup claim failed (status=%d err=%v)", status, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "OWNED.lock")); err != nil {
		return nil, fmt.Errorf("OWNED.lock missing after claim: %w", err)
	}

	// Second claim attempt MUST fail with 404 Not Found or 403 Forbidden (permanent disarm).
	status2, _, _ := postJSON(controlURL+"/api/v1/setup/claim", nil, map[string]string{
		"claim_token": claimTok,
		"email":       "attacker@local",
		"password":    "AttackerPass12345!",
	})
	if status2 != http.StatusNotFound && status2 != http.StatusForbidden {
		return nil, fmt.Errorf("expected second setup claim 404/403, got %d", status2)
	}
	rep.ClaimDisarmedVerified = true
	rep.StepsCompleted = append(rep.StepsCompleted, "claim_and_permanent_setup_disarm")

	sessionCookie, err := loginAndGetCookie(controlURL, ownerEmail, ownerPass)
	if err != nil {
		return nil, err
	}

	// -------------------------------------------------------------------------
	// Stage 2: Create Station + Dual MP3 Encoder Mounts (`mp3lame_rs` & `rusty_mp3`) + `oxivorbis`
	// -------------------------------------------------------------------------
	status, body, err := postJSON(controlURL+"/api/v1/stations", sessionCookie, map[string]any{
		"slug":       "verdi",
		"name":       "All-Verdi Opera House",
		"genre":      "Classical",
		"timezone":   "UTC",
		"dsp_preset": "classical",
		"enable_hls": false,
	})
	if err != nil || status != http.StatusCreated {
		return nil, fmt.Errorf("create station failed (status=%d body=%s err=%v)", status, string(body), err)
	}

	// Enable Live DJ MP3 recording and fast crossfade for burn-in verification.
	status, body, err = postJSON(controlURL+"/api/v1/stations/verdi/dsp", sessionCookie, map[string]any{
		"dsp_preset":      "classical",
		"share_encoders":  true,
		"record_live_dj":  true,
		"dj_crossfade_ms": 96,
	})
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("configure station DSP failed (status=%d body=%s err=%v)", status, string(body), err)
	}

	for _, m := range []map[string]any{
		{
			"mount_path":   "/classical.mp3",
			"display_name": "192k Classical MP3 (mp3lame-rs)",
			"format":       "mp3",
			"mp3_encoder":  "mp3lame_rs",
			"bitrate_kbps": 192,
			"is_default":   true,
		},
		{
			"mount_path":   "/general.mp3",
			"display_name": "128k Fast MP3 (rusty_mp3)",
			"format":       "mp3",
			"mp3_encoder":  "rusty_mp3",
			"bitrate_kbps": 128,
			"is_default":   false,
		},
		{
			"mount_path":   "/radio.ogg",
			"display_name": "128k Ogg Vorbis (oxivorbis)",
			"format":       "ogg_vorbis",
			"bitrate_kbps": 128,
			"is_default":   false,
		},
	} {
		stCode, mBody, mErr := postJSON(controlURL+"/api/v1/stations/verdi/mounts", sessionCookie, m)
		if mErr != nil || stCode != http.StatusCreated {
			return nil, fmt.Errorf("upsert mount %v failed (status=%d body=%s err=%v)", m["mount_path"], stCode, string(mBody), mErr)
		}
	}
	rep.StepsCompleted = append(rep.StepsCompleted, "dual_mp3_encoders_and_oxivorbis_mounts")

	// -------------------------------------------------------------------------
	// Stage 3: Unified-Account Bulk SFTP (`can_use_sftp` Toggle) + BS.1770-4 Loudness Scan
	// -------------------------------------------------------------------------
	sftpPort, err := allocLoopbackPort()
	if err != nil {
		return nil, err
	}
	sftpAddr := fmt.Sprintf("127.0.0.1:%d", sftpPort)
	sftpSrv, err := sftpd.NewUnifiedServer(
		filepath.Join(dataDir, "sftp_host_ed25519.pem"),
		store.AuthenticateSFTPPassword,
		store.AuthenticateSFTPPublicKey,
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("init sftpd: %w", err)
	}
	sftpLn, err := net.Listen("tcp", sftpAddr)
	if err != nil {
		return nil, err
	}
	defer sftpLn.Close()
	go func() { _ = sftpSrv.ServeListener(ctx, sftpLn) }()

	// Verify SFTP is blocked before `can_use_sftp` is toggled on.
	if err := trySFTPUploadOpera(sftpAddr, ownerEmail, ownerPass); err == nil {
		return nil, errors.New("expected SFTP login to be rejected when can_use_sftp is false")
	}

	// Enable `can_use_sftp` for the owner account via REST API.
	status, body, err = postJSON(controlURL+"/api/v1/users/sftp-access", sessionCookie, map[string]any{
		"email":        ownerEmail,
		"can_use_sftp": true,
	})
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("toggle user SFTP failed (status=%d body=%s err=%v)", status, string(body), err)
	}

	if err := trySFTPUploadOpera(sftpAddr, ownerEmail, ownerPass); err != nil {
		return nil, fmt.Errorf("unified SFTP opera upload failed: %w", err)
	}
	rep.SFTPUploadedTracks = 2

	stObj, err := store.GetStation("verdi")
	if err != nil {
		return nil, err
	}
	analyzedCount, _, _, err := web.RunEngineLibraryAnalysis(store, *stObj, runtimeDir, engineBin)
	if err != nil {
		return nil, fmt.Errorf("BS.1770 library analysis failed: %w", err)
	}
	if analyzedCount != 2 {
		return nil, fmt.Errorf("expected 2 BS.1770 analyzed tracks, got %d", analyzedCount)
	}
	rep.BS1770AnalyzedTracks = analyzedCount
	rep.StepsCompleted = append(rep.StepsCompleted, "unified_sftp_upload_and_bs1770_album_lufs")

	// -------------------------------------------------------------------------
	// Stage 4: Boot Loopback Icecast + Stock Nginx + `shostakovich-engine`
	// -------------------------------------------------------------------------
	icePort, err := allocLoopbackPort()
	if err != nil {
		return nil, err
	}
	djPort, err := allocLoopbackPort()
	if err != nil {
		return nil, err
	}
	nginxPort, err := allocLoopbackPort()
	if err != nil {
		return nil, err
	}

	stObj, err = store.SetStationLoopbackPorts("verdi", icePort, djPort)
	if err != nil {
		return nil, err
	}
	if err := web.MaterializeStationArtifacts(store, *stObj, runtimeDir); err != nil {
		return nil, fmt.Errorf("materialize station artifacts: %w", err)
	}
	stDir := filepath.Join(runtimeDir, "stations", "verdi")

	var stopIcecast func()
	if icecastBin != "" {
		iceCmd := exec.CommandContext(ctx, icecastBin, "-c", filepath.Join(stDir, "icecast.xml"))
		if err := iceCmd.Start(); err != nil {
			return nil, fmt.Errorf("start real icecast (%s): %w", icecastBin, err)
		}
		stopIcecast = func() {
			if iceCmd.Process != nil {
				_ = iceCmd.Process.Kill()
				_, _ = iceCmd.Process.Wait()
			}
		}
		rep.UsedRealIcecast = true
	} else {
		stopSink, sinkErr := startEmbeddedIcecastSink(icePort)
		if sinkErr != nil {
			return nil, sinkErr
		}
		stopIcecast = stopSink
	}
	defer stopIcecast()

	if err := waitTCPReady(fmt.Sprintf("127.0.0.1:%d", icePort), 5*time.Second); err != nil {
		return nil, fmt.Errorf("icecast loopback port %d did not come online: %w", icePort, err)
	}

	edgeBaseURL := fmt.Sprintf("http://127.0.0.1:%d", nginxPort)
	var stopEdge func()
	if nginxBin != "" {
		stopNgx, ngxErr := startUnprivilegedNginx(ctx, nginxBin, workDir, runtimeDir, controlAddr, nginxPort, store.ListStations())
		if ngxErr != nil {
			return nil, ngxErr
		}
		stopEdge = stopNgx
		rep.UsedRealNginx = true
	} else {
		stopProxy, pErr := startEmbeddedEdgeProxy(nginxPort, icePort, controlAddr, runtimeDir, stObj.PodcastsDir)
		if pErr != nil {
			return nil, pErr
		}
		stopEdge = stopProxy
	}
	defer stopEdge()

	if err := waitTCPReady(fmt.Sprintf("127.0.0.1:%d", nginxPort), 5*time.Second); err != nil {
		return nil, fmt.Errorf("edge nginx port %d did not come online: %w", nginxPort, err)
	}

	webSrv.ConfigureSFTPInfo(web.SFTPEndpointInfo{
		Enabled: true,
		Port:    int(sftpPort),
		HostKey: sftpSrv.HostAuthorizedKeyLine(),
	}, nil)

	// Launch real `shostakovich-engine` process!
	snapPath := filepath.Join(stDir, "snapshot.json")
	var engStderr bytes.Buffer
	engCmd := exec.CommandContext(ctx, engineBin,
		"--station", "verdi",
		"--runtime-dir", runtimeDir,
		"--snapshot", snapPath,
	)
	engCmd.Stderr = &engStderr
	if err := engCmd.Start(); err != nil {
		return nil, fmt.Errorf("start shostakovich-engine: %w", err)
	}
	defer func() {
		if engCmd != nil && engCmd.Process != nil {
			_ = engCmd.Process.Kill()
			_, _ = engCmd.Process.Wait()
		}
	}()

	diagLogs := func() string {
		iceErr, _ := os.ReadFile(filepath.Join(stDir, "icecast-logs", "error.log"))
		ngxErr, _ := os.ReadFile(filepath.Join(workDir, "nginx-run", "error.log"))
		return fmt.Sprintf("engine_stderr=%q icecast_err=%q nginx_err=%q",
			engStderr.String(), string(iceErr), string(ngxErr))
	}

	// Stream live bytes through portless nginx URLs for all 3 mounts (`mp3lame_rs`, `rusty_mp3`, `oxivorbis`)!
	classicalBytes, err := readLiveStreamChunk(ctx, edgeBaseURL+"/verdi/stream/classical.mp3", 4096)
	if err != nil {
		return nil, fmt.Errorf("stream /verdi/stream/classical.mp3 (mp3lame_rs): %w (%s)", err, diagLogs())
	}
	if !containsMP3Sync(classicalBytes) {
		return nil, errors.New("classical.mp3 stream did not contain valid MPEG-1 Layer III sync frames")
	}
	rep.ClassicalMP3Bytes = len(classicalBytes)

	generalBytes, err := readLiveStreamChunk(ctx, edgeBaseURL+"/verdi/stream/general.mp3", 4096)
	if err != nil {
		return nil, fmt.Errorf("stream /verdi/stream/general.mp3 (rusty_mp3): %w", err)
	}
	if !containsMP3Sync(generalBytes) {
		return nil, errors.New("general.mp3 stream did not contain valid MPEG-1 Layer III sync frames")
	}
	rep.GeneralMP3Bytes = len(generalBytes)

	oggBytes, err := readLiveStreamChunk(ctx, edgeBaseURL+"/verdi/stream/radio.ogg", 2048)
	if err != nil {
		return nil, fmt.Errorf("stream /verdi/stream/radio.ogg (oxivorbis): %w", err)
	}
	if !bytes.Contains(oggBytes, []byte("OggS")) {
		return nil, errors.New("radio.ogg stream did not contain OggS page magic")
	}
	rep.OggVorbisBytes = len(oggBytes)

	// Verify static `/verdi/nowplaying.json` served by the edge!
	npResp, err := http.Get(edgeBaseURL + "/verdi/nowplaying.json")
	if err != nil {
		return nil, fmt.Errorf("GET /verdi/nowplaying.json: %w", err)
	}
	npRaw, _ := io.ReadAll(npResp.Body)
	_ = npResp.Body.Close()
	if npResp.StatusCode != http.StatusOK || !bytes.Contains(npRaw, []byte(`"verdi"`)) {
		return nil, fmt.Errorf("unexpected /verdi/nowplaying.json (%d): %s", npResp.StatusCode, string(npRaw))
	}
	rep.StepsCompleted = append(rep.StepsCompleted, "live_portless_nginx_icecast_streaming_verified")

	// -------------------------------------------------------------------------
	// Stage 5: Mid-Opera Crash (`SIGKILL`) & `cursor.json` Resume + WebDJ + RSS 2.0 Podcast
	// -------------------------------------------------------------------------
	sockPath := filepath.Join(stDir, "engine.sock")
	if _, err := runner.CallEngineRPC(sockPath, "engine.ping", nil); err != nil {
		return nil, fmt.Errorf("engine.ping over unix socket failed: %w", err)
	}
	if _, err := os.Stat(filepath.Join(stDir, "cursor.json")); err != nil {
		return nil, fmt.Errorf("cursor.json not persisted before crash test: %w", err)
	}

	// Simulate abrupt mid-opera crash (`SIGKILL`) and supervisor respawn!
	_ = engCmd.Process.Kill()
	_, _ = engCmd.Process.Wait()
	_ = os.Remove(sockPath)

	engCmd = exec.CommandContext(ctx, engineBin,
		"--station", "verdi",
		"--runtime-dir", runtimeDir,
		"--snapshot", snapPath,
	)
	if err := engCmd.Start(); err != nil {
		return nil, fmt.Errorf("respawn shostakovich-engine after crash: %w", err)
	}

	resumedBytes, err := readLiveStreamChunk(ctx, edgeBaseURL+"/verdi/stream/classical.mp3", 2048)
	if err != nil || !containsMP3Sync(resumedBytes) {
		return nil, fmt.Errorf("stream did not resume cleanly from cursor.json after crash: %v", err)
	}
	rep.MidAlbumCrashResumed = true
	rep.StepsCompleted = append(rep.StepsCompleted, "mid_opera_crash_and_cursor_json_resume")

	// Stream live 48 kHz 16-bit stereo PCM through the edge WebSocket into WebDJ -> LiveDjBridge!
	if err := streamWebDJThroughEdge(fmt.Sprintf("127.0.0.1:%d", nginxPort), sessionCookie); err != nil {
		return nil, fmt.Errorf("WebDJ live takeover through edge failed: %w", err)
	}

	var recordedName string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		ents, _ := os.ReadDir(stObj.RecordingsDir)
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".mp3") {
				if info, iErr := e.Info(); iErr == nil && info.Size() > 256 {
					recordedName = e.Name()
					break
				}
			}
		}
		if recordedName != "" {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if recordedName == "" {
		return nil, errors.New("WebDJ live broadcast did not produce an MP3 recording in RecordingsDir")
	}
	rep.WebDJRecordedFile = recordedName
	rep.StepsCompleted = append(rep.StepsCompleted, "webdj_websocket_live_takeover_and_mp3_recording")

	// Publish that recorded broadcast to the station's RSS 2.0 Podcast feed and fetch through nginx!
	status, body, err = postJSON(controlURL+"/api/v1/stations/verdi/podcast/episodes", sessionCookie, map[string]string{
		"recording_filename": recordedName,
		"title":              "Verdi Live Intermission Commentary",
		"description":        "Recorded live via WebDJ and published to static nginx RSS 2.0",
	})
	if err != nil || status != http.StatusCreated {
		return nil, fmt.Errorf("publish podcast episode failed (status=%d body=%s err=%v)", status, string(body), err)
	}
	// Re-materialize station artifacts so podcast.xml reflects the published episode.
	stUpdated, _ := store.GetStation("verdi")
	_ = web.MaterializeStationArtifacts(store, *stUpdated, runtimeDir)

	rssResp, err := http.Get(edgeBaseURL + "/verdi/podcast.xml")
	if err != nil {
		return nil, fmt.Errorf("GET /verdi/podcast.xml: %w", err)
	}
	rssRaw, _ := io.ReadAll(rssResp.Body)
	_ = rssResp.Body.Close()
	if rssResp.StatusCode != http.StatusOK || !bytes.Contains(rssRaw, []byte(recordedName)) {
		return nil, fmt.Errorf("podcast.xml missing published episode (%d): %s", rssResp.StatusCode, string(rssRaw))
	}

	encResp, err := http.Get(edgeBaseURL + "/verdi/podcasts/" + recordedName)
	if err != nil {
		return nil, fmt.Errorf("GET /verdi/podcasts/%s: %w", recordedName, err)
	}
	encBytes, _ := io.ReadAll(encResp.Body)
	_ = encResp.Body.Close()
	if encResp.StatusCode != http.StatusOK || len(encBytes) < 256 {
		return nil, fmt.Errorf("podcast audio enclosure download failed (%d, %d bytes)", encResp.StatusCode, len(encBytes))
	}
	rep.PodcastRSSVerified = true
	rep.StepsCompleted = append(rep.StepsCompleted, "podcast_rss2_and_static_enclosure_delivery")

	return rep, nil
}

func startUnprivilegedNginx(
	ctx context.Context,
	nginxBin, workDir, runtimeDir, controlAddr string,
	nginxPort uint16,
	stations []state.Station,
) (func(), error) {
	ngxDir := filepath.Join(workDir, "nginx-run")
	for _, sub := range []string{"body", "proxy", "fastcgi", "uwsgi", "scgi"} {
		if err := os.MkdirAll(filepath.Join(ngxDir, sub), 0o755); err != nil {
			return nil, err
		}
	}

	siteConf, err := edge.RenderNginxConfig(edge.NginxPlatformInput{
		PublicHost:         "127.0.0.1",
		RuntimeDir:         runtimeDir,
		ControlLoopback:    controlAddr,
		HTTPListenPort:     int(nginxPort),
		ListenLoopbackOnly: true,
		Stations:           stations,
	})
	if err != nil {
		return nil, err
	}
	sitePath := filepath.Join(ngxDir, "site.conf")
	if err := os.WriteFile(sitePath, []byte(siteConf), 0o644); err != nil {
		return nil, err
	}

	ngxSlash := filepath.ToSlash(ngxDir)
	siteSlash := filepath.ToSlash(sitePath)
	wrapper := fmt.Sprintf(`daemon off;
master_process off;
worker_processes 1;
pid %s/nginx.pid;
error_log %s/error.log warn;

events {
    worker_connections 128;
}

http {
    default_type application/octet-stream;
    access_log %s/access.log;
    client_body_temp_path %s/body;
    proxy_temp_path       %s/proxy;
    fastcgi_temp_path     %s/fastcgi;
    uwsgi_temp_path       %s/uwsgi;
    scgi_temp_path        %s/scgi;

    include %s;
}
`, ngxSlash, ngxSlash, ngxSlash, ngxSlash, ngxSlash, ngxSlash, ngxSlash, ngxSlash, siteSlash)

	wrapperPath := filepath.Join(ngxDir, "nginx.conf")
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o644); err != nil {
		return nil, err
	}

	if out, testErr := exec.CommandContext(ctx, nginxBin, "-p", ngxDir, "-c", wrapperPath, "-t").CombinedOutput(); testErr != nil {
		return nil, fmt.Errorf("nginx -t failed: %v (%s)", testErr, string(out))
	}

	cmd := exec.CommandContext(ctx, nginxBin, "-p", ngxDir, "-c", wrapperPath)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start nginx: %w", err)
	}
	return func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}, nil
}

// startEmbeddedIcecastSink provides an in-process Icecast 2.5 loopback compatible server
// on developer hosts where stock `icecast` is not installed (such as Windows CI).
func startEmbeddedIcecastSink(port uint16) (func(), error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}

	var mu sync.Mutex
	subs := make(map[string][]chan []byte)
	burst := make(map[string][]byte)

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				reqLine, rErr := br.ReadString('\n')
				if rErr != nil {
					return
				}
				parts := strings.Fields(strings.TrimSpace(reqLine))
				if len(parts) < 2 {
					return
				}
				method, path := parts[0], parts[1]
				expectContinue := false
				for {
					line, hErr := br.ReadString('\n')
					if hErr != nil || line == "\r\n" || line == "\n" {
						break
					}
					if strings.HasPrefix(strings.ToLower(line), "expect:") && strings.Contains(strings.ToLower(line), "100-continue") {
						expectContinue = true
					}
				}

				switch method {
				case "PUT", "SOURCE":
					if expectContinue {
						_, _ = c.Write([]byte("HTTP/1.1 100 Continue\r\n\r\n"))
					} else {
						_, _ = c.Write([]byte("HTTP/1.0 200 OK\r\n\r\n"))
					}
					buf := make([]byte, 4096)
					for {
						n, err := br.Read(buf)
						if n > 0 {
							chunk := append([]byte(nil), buf[:n]...)
							mu.Lock()
							b := append(burst[path], chunk...)
							if len(b) > 32768 {
								b = b[len(b)-32768:]
							}
							burst[path] = b
							for _, ch := range subs[path] {
								select {
								case ch <- chunk:
								default:
								}
							}
							mu.Unlock()
						}
						if err != nil {
							return
						}
					}
				case "GET":
					if strings.HasPrefix(path, "/admin/") {
						_, _ = c.Write([]byte("HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\nOK"))
						return
					}
					ctype := "audio/mpeg"
					if strings.HasSuffix(path, ".ogg") {
						ctype = "application/ogg"
					}
					_, _ = fmt.Fprintf(c, "HTTP/1.0 200 OK\r\nContent-Type: %s\r\n\r\n", ctype)
					ch := make(chan []byte, 32)
					mu.Lock()
					initBurst := append([]byte(nil), burst[path]...)
					subs[path] = append(subs[path], ch)
					mu.Unlock()
					if len(initBurst) > 0 {
						_, _ = c.Write(initBurst)
					}
					for pkt := range ch {
						if _, wErr := c.Write(pkt); wErr != nil {
							return
						}
					}
				}
			}(conn)
		}
	}()

	return func() { _ = ln.Close() }, nil
}

func startEmbeddedEdgeProxy(nginxPort, icePort uint16, controlAddr, runtimeDir, podcastsDir string) (func(), error) {
	ctrlURL, _ := url.Parse("http://" + controlAddr)
	iceURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", icePort))
	ctrlProxy := httputil.NewSingleHostReverseProxy(ctrlURL)
	iceProxy := httputil.NewSingleHostReverseProxy(iceURL)

	mux := http.NewServeMux()
	mux.HandleFunc("/verdi/stream/", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/" + strings.TrimPrefix(r.URL.Path, "/verdi/stream/")
		iceProxy.ServeHTTP(w, r)
	})
	mux.HandleFunc("/verdi/nowplaying.json", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(runtimeDir, "stations", "verdi", "public", "nowplaying.json"))
	})
	mux.HandleFunc("/verdi/podcast.xml", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(runtimeDir, "stations", "verdi", "public", "podcast.xml"))
	})
	mux.Handle("/verdi/podcasts/", http.StripPrefix("/verdi/podcasts/", http.FileServer(http.Dir(podcastsDir))))
	mux.Handle("/", ctrlProxy)

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", nginxPort))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	return func() { _ = srv.Close() }, nil
}

func trySFTPUploadOpera(sftpAddr, email, password string) error {
	sshCfg := &ssh.ClientConfig{
		User:            email,
		Auth:            []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	sshConn, err := ssh.Dial("tcp", sftpAddr, sshCfg)
	if err != nil {
		return err
	}
	defer sshConn.Close()

	cli, err := sftp.NewClient(sshConn)
	if err != nil {
		return err
	}
	defer cli.Close()

	if err := cli.MkdirAll("/verdi/Verdi/Aida"); err != nil {
		return err
	}
	mov1 := synthesizeStereoWAV48k(48000*3, 440.0)
	mov2 := synthesizeStereoWAV48k(48000*3, 554.37)

	for name, data := range map[string][]byte{
		"/verdi/Verdi/Aida/1-01 Prelude.wav":      mov1,
		"/verdi/Verdi/Aida/1-02 Celeste Aida.wav": mov2,
	} {
		f, cErr := cli.Create(name)
		if cErr != nil {
			return cErr
		}
		if _, wErr := f.Write(data); wErr != nil {
			_ = f.Close()
			return wErr
		}
		if cErr := f.Close(); cErr != nil {
			return cErr
		}
	}
	return nil
}

func synthesizeStereoWAV48k(frames int, freqHz float64) []byte {
	dataBytes := uint32(frames * 4)
	buf := bytes.NewBuffer(make([]byte, 0, 44+int(dataBytes)))
	buf.WriteString("RIFF")
	_ = binary.Write(buf, binary.LittleEndian, uint32(36)+dataBytes)
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(buf, binary.LittleEndian, uint32(48000))
	_ = binary.Write(buf, binary.LittleEndian, uint32(48000*4))
	_ = binary.Write(buf, binary.LittleEndian, uint16(4))
	_ = binary.Write(buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(buf, binary.LittleEndian, dataBytes)

	for i := 0; i < frames; i++ {
		s := int16(math.Sin(2.0*math.Pi*freqHz*float64(i)/48000.0) * 9000.0)
		_ = binary.Write(buf, binary.LittleEndian, s)
		_ = binary.Write(buf, binary.LittleEndian, s)
	}
	return buf.Bytes()
}

func readLiveStreamChunk(parentCtx context.Context, streamURL string, minBytes int) ([]byte, error) {
	deadline := time.Now().Add(8 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		reqCtx, cancel := context.WithTimeout(parentCtx, 3*time.Second)
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, streamURL, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			time.Sleep(120 * time.Millisecond)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			time.Sleep(120 * time.Millisecond)
			continue
		}
		out := make([]byte, 0, minBytes+1024)
		tmp := make([]byte, 2048)
		for len(out) < minBytes {
			n, rErr := resp.Body.Read(tmp)
			if n > 0 {
				out = append(out, tmp[:n]...)
			}
			if rErr != nil {
				lastErr = rErr
				break
			}
		}
		_ = resp.Body.Close()
		cancel()
		if len(out) >= minBytes {
			return out, nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return nil, fmt.Errorf("timed out waiting for %d bytes from %s (last=%v)", minBytes, streamURL, lastErr)
}

func containsMP3Sync(b []byte) bool {
	for i := 0; i+1 < len(b); i++ {
		// MPEG-1 Layer III sync word: 0xFF followed by 0xFA or 0xFB
		if b[i] == 0xFF && (b[i+1]&0xFE) == 0xFA {
			return true
		}
	}
	return false
}

func streamWebDJThroughEdge(edgeHostPort string, session *http.Cookie) error {
	conn, err := net.DialTimeout("tcp", edgeHostPort, 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	req := fmt.Sprintf(
		"GET /api/v1/stations/verdi/webdj?title=Verdi+Live+Intermission HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"Cookie: %s=%s\r\n\r\n",
		edgeHostPort, session.Name, session.Value,
	)
	if _, err := conn.Write([]byte(req)); err != nil {
		return err
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		return fmt.Errorf("expected HTTP 101 WebSocket upgrade, got %q (err=%v)", statusLine, err)
	}
	for {
		line, hErr := br.ReadString('\n')
		if hErr != nil || line == "\r\n" || line == "\n" {
			break
		}
	}

	// Stream 24 quanta (24 * 1152 stereo 16-bit frames = 110,592 bytes = 576 ms) in 12 masked binary frames.
	chunkFrames := 1152 * 2
	pcm := make([]byte, chunkFrames*4)
	for i := 0; i < chunkFrames; i++ {
		s := int16(math.Sin(2.0*math.Pi*330.0*float64(i)/48000.0) * 10000.0)
		binary.LittleEndian.PutUint16(pcm[i*4:], uint16(s))
		binary.LittleEndian.PutUint16(pcm[i*4+2:], uint16(s))
	}
	for frameIdx := 0; frameIdx < 12; frameIdx++ {
		if err := writeMaskedWSFrame(conn, 0x2, pcm); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Hold connection briefly so the engine's 24 ms render loop consumes and records the live DJ ring.
	time.Sleep(350 * time.Millisecond)
	_ = writeMaskedWSFrame(conn, 0x8, nil)
	return nil
}

func writeMaskedWSFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr bytes.Buffer
	hdr.WriteByte(0x80 | (opcode & 0x0F))
	n := len(payload)
	switch {
	case n < 126:
		hdr.WriteByte(0x80 | byte(n))
	case n <= 65535:
		hdr.WriteByte(0x80 | 126)
		_ = binary.Write(&hdr, binary.BigEndian, uint16(n))
	default:
		hdr.WriteByte(0x80 | 127)
		_ = binary.Write(&hdr, binary.BigEndian, uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr.Write(mask[:])

	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := w.Write(hdr.Bytes()); err != nil {
		return err
	}
	_, err := w.Write(masked)
	return err
}

func waitTCPReady(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(60 * time.Millisecond)
	}
	return fmt.Errorf("timeout connecting to %s", addr)
}

func postJSON(endpoint string, cookie *http.Cookie, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, nil
}

func loginAndGetCookie(controlURL, email, password string) (*http.Cookie, error) {
	raw, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, err := http.Post(controlURL+"/api/v1/auth/login", "application/json", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("login returned HTTP %d", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "shostakovich_session" {
			return c, nil
		}
	}
	return nil, errors.New("missing shostakovich_session cookie")
}
