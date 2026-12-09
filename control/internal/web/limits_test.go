// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
)

func TestRequestBodiesAreCappedPerRoute(t *testing.T) {
	store, err := state.Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, t.TempDir())
	srv.SetMaxUploadBytes(8 << 20)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	post := func(path string, n int) int {
		resp, err := http.Post(ts.URL+path, "application/json", bytes.NewReader(make([]byte, n)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if got := post("/api/v1/auth/login", int(MaxJSONBodyBytes)+1); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized login body: status %d, want 413", got)
	}
	// Uploads get their own, larger limit: a 2 MiB body passes the size gate
	// (and is then refused for lack of a session, not for its size).
	if got := post("/api/v1/stations/demo/files/upload", 2<<20); got == http.StatusRequestEntityTooLarge {
		t.Fatal("2 MiB upload rejected by the JSON limit")
	}
	if got := post("/api/v1/stations/demo/files/upload", 9<<20); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload above the configured limit: status %d, want 413", got)
	}
}
