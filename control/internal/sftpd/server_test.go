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

func TestEmbeddedSFTPServerUploadHierarchyChrootSafetyAndAutoScanTrigger(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyDir := t.TempDir()
	stationMediaRoot := t.TempDir()
	var mutationsTriggered atomic.Int32

	srv, err := NewServer(
		filepath.Join(keyDir, "sftp_host_ed25519.pem"),
		func(stationSlug, email, password string) (*AuthResult, error) {
			if stationSlug == "classical" && email == "anne@skydancer.net" && password == "Symphony-No-7" {
				return &AuthResult{
					StationSlug: "classical",
					RootDir:     stationMediaRoot,
					ReadOnly:    false,
				}, nil
			}
			return nil, errors.New("unauthorized")
		},
		func(stationSlug string) {
			if stationSlug == "classical" {
				mutationsTriggered.Add(1)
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

	// Connect with our own pure-Go SFTPClient pinned to the embedded server's Ed25519 host key!
	client, err := storage.NewSFTPClient(storage.RemoteConfig{
		EndpointOrHost:        "127.0.0.1",
		Port:                  tcpAddr.Port,
		Username:              "classical:anne@skydancer.net",
		Password:              "Symphony-No-7",
		HostKeyAuthorizedLine: srv.HostAuthorizedKeyLine(),
		RemoteBasePath:        "/",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := client.VerifyConnection(ctx); err != nil {
		t.Fatalf("VerifyConnection failed: %v", err)
	}

	// 1. Upload multi-disc Verdi/Aida tracks into Artist -> Album Folder hierarchy over SFTP
	if err := client.Upload(ctx, "Verdi/Aida/2-01 O patria mia.flac", bytes.NewReader([]byte("disc2-trk1"))); err != nil {
		t.Fatalf("upload 2-01 failed: %v", err)
	}
	if err := client.Upload(ctx, "Verdi/Aida/1 - 01 Prelude.flac", bytes.NewReader([]byte("disc1-trk1"))); err != nil {
		t.Fatalf("upload 1-01 failed: %v", err)
	}

	if mutationsTriggered.Load() < 2 {
		t.Fatalf("expected auto-scan mutation hook to fire on both uploads, got %d", mutationsTriggered.Load())
	}

	// 2. Verify hidden .shostakovich-sentinel cannot be overwritten or tampered with over SFTP
	if err := client.Upload(ctx, ".shostakovich-sentinel", bytes.NewReader([]byte("spoof"))); err == nil {
		t.Fatal("expected SFTP server to forbid writing .shostakovich-sentinel")
	}

	// 3. Verify uploaded hierarchy scans cleanly in Disc 1 -> Disc 2 order!
	cat := playlist.ScanLibraryHierarchy([]playlist.StorageRoot{{Name: "default", Path: stationMediaRoot}})
	if len(cat.Albums) != 1 || len(cat.Albums[0].Tracks) != 2 {
		t.Fatalf("expected 1 Aida album with 2 tracks after SFTP upload, got %+v", cat.Albums)
	}
	if cat.Albums[0].Tracks[0].Title != "Prelude" || cat.Albums[0].Tracks[1].Title != "O patria mia" {
		t.Fatalf("unexpected scanned track order: %+v", cat.Albums[0].Tracks)
	}

	// 4. Verify downloaded content matches byte-for-byte
	var dlBuf bytes.Buffer
	if _, err := client.Download(ctx, "Verdi/Aida/1 - 01 Prelude.flac", &dlBuf); err != nil {
		t.Fatalf("download failed: %v", err)
	}
	if dlBuf.String() != "disc1-trk1" {
		t.Fatalf("unexpected downloaded content %q", dlBuf.String())
	}

	// Ensure nothing escaped outside stationMediaRoot
	if _, err := os.Stat(filepath.Join(stationMediaRoot, "Verdi", "Aida", "1 - 01 Prelude.flac")); err != nil {
		t.Fatal(err)
	}
}
