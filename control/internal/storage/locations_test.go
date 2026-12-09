// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingMountSentinelEntersUnavailableAndRecoversOnRemount(t *testing.T) {
	ctx := context.Background()
	mountDir := t.TempDir()

	loc := StorageLocation{
		ID:        1,
		Name:      "tank-classical",
		Purpose:   PurposeMedia,
		Backend:   BackendOffJailLocal,
		Access:    AccessManaged,
		LocalPath: mountDir,
		HostOS:    HostFreeBSDZFS,
	}

	if err := InitializeLocation(ctx, &loc); err != nil {
		t.Fatalf("InitializeLocation failed: %v", err)
	}
	if loc.Health != HealthHealthy || loc.SentinelUUID == "" {
		t.Fatalf("expected healthy location with sentinel UUID, got %+v", loc)
	}

	// Simulate unmounted FreeBSD nullfs / ZFS dataset (empty mountpoint directory without sentinel)
	sentinelPath := filepath.Join(mountDir, mountSentinelFilename)
	savedSentinel, err := os.ReadFile(sentinelPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sentinelPath); err != nil {
		t.Fatal(err)
	}

	err = VerifyLocation(ctx, &loc)
	if !errors.Is(err, ErrMountSentinelMissing) || loc.Health != HealthUnavailable {
		t.Fatalf("expected ErrMountSentinelMissing and HealthUnavailable on unmount, got err=%v health=%s", err, loc.Health)
	}

	// Simulate remount restoring the dataset's sentinel
	if err := os.WriteFile(sentinelPath, savedSentinel, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLocation(ctx, &loc); err != nil || loc.Health != HealthHealthy {
		t.Fatalf("expected location to recover to HealthHealthy on remount, got err=%v health=%s", err, loc.Health)
	}
}

func TestWebDAVListAndLookaheadCachePinsActiveAlbumUnits(t *testing.T) {
	ctx := context.Background()

	// Spin up an RFC 4918 WebDAV test server hosting Verdi/Aida and Queen/Innuendo
	files := map[string][]byte{
		"/music/Verdi/Aida/1 - 01 Prelude.flac":    []byte("aida-prelude-bytes-123456"),   // 25 bytes
		"/music/Queen/Innuendo/01 - Innuendo.flac": []byte("queen-innuendo-bytes-123456"), // 27 bytes
	}
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "radio" || pass != "symphony7" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			switch r.URL.Path {
			case "/music/":
				fmt.Fprint(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">
					<D:response><D:href>/music/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
					<D:response><D:href>/music/Verdi/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
				</D:multistatus>`)
			case "/music/Verdi/":
				fmt.Fprint(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">
					<D:response><D:href>/music/Verdi/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
					<D:response><D:href>/music/Verdi/Aida/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
				</D:multistatus>`)
			case "/music/Verdi/Aida/":
				fmt.Fprint(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">
					<D:response><D:href>/music/Verdi/Aida/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
					<D:response><D:href>/music/Verdi/Aida/1%20-%2001%20Prelude.flac</D:href><D:propstat><D:prop><D:resourcetype/><D:getcontentlength>25</D:getcontentlength></D:prop></D:propstat></D:response>
				</D:multistatus>`)
			}
		case http.MethodGet:
			if body, exists := files[r.URL.Path]; exists {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer davSrv.Close()

	client, err := NewWebDAVClient(RemoteConfig{
		EndpointOrHost: davSrv.URL,
		RemoteBasePath: "/music",
		Username:       "radio",
		Password:       "symphony7",
	})
	if err != nil {
		t.Fatal(err)
	}

	objs, err := client.ListFiles(ctx)
	if err != nil || len(objs) != 1 || objs[0].RelativePath != "Verdi/Aida/1 - 01 Prelude.flac" {
		t.Fatalf("unexpected WebDAV ListFiles result: objs=%+v err=%v", objs, err)
	}

	// Cache capped at 30 bytes: pinning Aida (25B) + prefetching unpinned Queen (27B)
	// must protect pinned Aida from eviction!
	cache, err := NewLookaheadCache(t.TempDir(), 30)
	if err != nil {
		t.Fatal(err)
	}
	aidaPath, err := cache.Prefetch(ctx, "nas-webdav", client, "Verdi/Aida/1 - 01 Prelude.flac", true)
	if err != nil {
		t.Fatal(err)
	}
	queenPath, err := cache.Prefetch(ctx, "nas-webdav", client, "Queen/Innuendo/01 - Innuendo.flac", false)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(aidaPath); err != nil {
		t.Fatalf("pinned Aida file must NEVER be evicted while active: %v", err)
	}
	if _, err := os.Stat(queenPath); !os.IsNotExist(err) {
		t.Fatalf("expected unpinned overflow file to be LRU-evicted over 30-byte cap")
	}
}
