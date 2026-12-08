// SPDX-License-Identifier: GPL-3.0-only

package sftpd

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
)

func TestUnifiedAccountSFTPToggleVirtualMultiStationTreeAndAutoScan(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyDir := t.TempDir()
	classicalRoot := t.TempDir()
	rockRoot := t.TempDir()

	var canUseSFTP atomic.Bool
	canUseSFTP.Store(true) // Toggle starts ON

	var classicalScans atomic.Int32
	var rockScans atomic.Int32

	srv, err := NewUnifiedServer(
		filepath.Join(keyDir, "sftp_host_ed25519.pem"),
		func(loginUser, password string) (*SessionGrant, error) {
			pinned, email := SplitOptionalStationLogin(loginUser)
			if email != "anne@skydancer.net" || password != "Symphony-No-7" {
				return nil, errors.New("invalid credentials")
			}
			// Per-user SFTP permission toggle check!
			if !canUseSFTP.Load() {
				return nil, errors.New("SFTP file operations disabled for this user")
			}
			return &SessionGrant{
				Email:         email,
				PinnedStation: pinned,
				Mounts: map[string]StationMount{
					"classical": {StationSlug: "classical", RootDir: classicalRoot, ReadOnly: false},
					"rock":      {StationSlug: "rock", RootDir: rockRoot, ReadOnly: false},
				},
			}, nil
		},
		nil,
		func(stationSlug string) {
			switch stationSlug {
			case "classical":
				classicalScans.Add(1)
			case "rock":
				rockScans.Add(1)
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	go func() {
		_ = srv.ServeListener(ctx, ln)
	}()

	// 1. Connect using normal Shostakovich user email ("anne@skydancer.net") — NO separate SFTP user!
	client, err := storage.NewSFTPClient(storage.RemoteConfig{
		EndpointOrHost:        "127.0.0.1",
		Port:                  tcpAddr.Port,
		Username:              "anne@skydancer.net",
		Password:              "Symphony-No-7",
		HostKeyAuthorizedLine: srv.HostAuthorizedKeyLine(),
		RemoteBasePath:        "/",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := client.VerifyConnection(ctx); err != nil {
		t.Fatalf("VerifyConnection with unified email failed: %v", err)
	}

	// 2. Upload directly into `/classical/Verdi/Aida/...` and `/rock/Queen/Innuendo/...` in one unified account!
	if err := client.Upload(ctx, "classical/Verdi/Aida/2-01 O patria mia.flac", bytes.NewReader([]byte("disc2-trk1"))); err != nil {
		t.Fatalf("upload classical 2-01 failed: %v", err)
	}
	if err := client.Upload(ctx, "classical/Verdi/Aida/1 - 01 Prelude.flac", bytes.NewReader([]byte("disc1-trk1"))); err != nil {
		t.Fatalf("upload classical 1-01 failed: %v", err)
	}
	if err := client.Upload(ctx, "rock/Queen/Innuendo/01 - Innuendo.flac", bytes.NewReader([]byte("queen-trk1"))); err != nil {
		t.Fatalf("upload rock 01 failed: %v", err)
	}

	if classicalScans.Load() != 2 || rockScans.Load() != 1 {
		t.Fatalf("expected auto-scan hooks classical=2 rock=1, got classical=%d rock=%d",
			classicalScans.Load(), rockScans.Load())
	}

	// 3. Verify writing directly into virtual `/` or `.shostakovich-sentinel` is forbidden
	if err := client.Upload(ctx, "loose-root-file.mp3", bytes.NewReader([]byte("bad"))); err == nil {
		t.Fatal("expected virtual root `/` to forbid loose file writes outside station folders")
	}
	if err := client.Upload(ctx, "classical/.shostakovich-sentinel", bytes.NewReader([]byte("spoof"))); err == nil {
		t.Fatal("expected SFTP server to forbid writing .shostakovich-sentinel")
	}

	// 4. Verify scanned multi-disc Aida order in classicalRoot
	cat := playlist.ScanLibraryHierarchy([]playlist.StorageRoot{{Name: "default", Path: classicalRoot}})
	if len(cat.Albums) != 1 || len(cat.Albums[0].Tracks) != 2 ||
		cat.Albums[0].Tracks[0].Title != "Prelude" ||
		cat.Albums[0].Tracks[1].Title != "O patria mia" {
		t.Fatalf("unexpected scanned classical catalog: %+v", cat.Albums)
	}
	if _, err := os.Stat(filepath.Join(rockRoot, "Queen", "Innuendo", "01 - Innuendo.flac")); err != nil {
		t.Fatal(err)
	}

	// 5. Toggle `can_use_sftp = false` -> SFTP connection MUST immediately be denied!
	canUseSFTP.Store(false)
	if err := client.VerifyConnection(ctx); err == nil {
		t.Fatal("expected SFTP login to be rejected immediately when user's can_use_sftp toggle is OFF")
	}
}
