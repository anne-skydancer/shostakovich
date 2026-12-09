// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary doubles as a fake nginx: with FAKE_NGINX set, it exits
// 0 for "-t" and "-s reload", or 1 for "-t" when FAKE_NGINX=fail-test.
func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_NGINX"); mode != "" {
		if len(os.Args) > 1 && os.Args[1] == "-t" && mode == "fail-test" {
			os.Stderr.WriteString("nginx: [emerg] unexpected \"}\"\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newTestWatcher(t *testing.T, mode string) (*ReloadWatcher, string) {
	t.Helper()
	runDir := t.TempDir()
	confD := t.TempDir()
	if err := os.MkdirAll(filepath.Join(runDir, "nginx"), 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_NGINX", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &ReloadWatcher{
		RuntimeDir: runDir,
		ActivePath: filepath.Join(confD, "shostakovich.conf"),
		NginxBin:   exe,
	}, runDir
}

func writeCandidate(t *testing.T, runDir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(runDir, "nginx", CandidateConfName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReloadWatcherInstallsCandidateOnRequest(t *testing.T) {
	w, runDir := newTestWatcher(t, "ok")
	ctx := context.Background()

	writeCandidate(t, runDir, "server { listen 80; }\n")
	if err := RequestNginxReload(runDir); err != nil {
		t.Fatal(err)
	}
	w.handle(ctx, false)

	got, err := os.ReadFile(w.ActivePath)
	if err != nil {
		t.Fatalf("active config not installed: %v", err)
	}
	if string(got) != "server { listen 80; }\n" {
		t.Fatalf("active config = %q", got)
	}
	st := ReadReloadStatus(runDir)
	if st == nil || !st.OK || st.RequestedAt.IsZero() {
		t.Fatalf("status = %+v, want ok with request time", st)
	}

	// An unchanged request is not handled twice.
	writeCandidate(t, runDir, "server { listen 81; }\n")
	w.handle(ctx, false)
	if got, _ := os.ReadFile(w.ActivePath); strings.Contains(string(got), "81") {
		t.Fatal("reloaded without a new request")
	}
	// A new request is.
	if err := RequestNginxReload(runDir); err != nil {
		t.Fatal(err)
	}
	w.handle(ctx, false)
	if got, _ := os.ReadFile(w.ActivePath); !strings.Contains(string(got), "81") {
		t.Fatal("new request did not install the new candidate")
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(w.ActivePath), "*.conf"))
	if len(leftovers) != 1 {
		t.Fatalf("conf.d should hold only shostakovich.conf, found %v", leftovers)
	}
}

func TestReloadWatcherRollsBackWhenNginxTestFails(t *testing.T) {
	w, runDir := newTestWatcher(t, "ok")
	ctx := context.Background()
	writeCandidate(t, runDir, "server { good; }\n")
	w.handle(ctx, true)

	t.Setenv("FAKE_NGINX", "fail-test")
	writeCandidate(t, runDir, "server { broken\n")
	if err := RequestNginxReload(runDir); err != nil {
		t.Fatal(err)
	}
	w.handle(ctx, false)

	got, _ := os.ReadFile(w.ActivePath)
	if string(got) != "server { good; }\n" {
		t.Fatalf("active config after failed test = %q, want last good", got)
	}
	st := ReadReloadStatus(runDir)
	if st == nil || st.OK || !strings.Contains(st.Error, "nginx -t failed") {
		t.Fatalf("status = %+v, want failure", st)
	}
}

func TestReloadWatcherRefusesSymlinkedCandidate(t *testing.T) {
	w, runDir := newTestWatcher(t, "ok")
	secret := filepath.Join(t.TempDir(), "master.passwd")
	if err := os.WriteFile(secret, []byte("root:$6$hash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(runDir, "nginx", CandidateConfName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	w.handle(context.Background(), true)

	if _, err := os.Stat(w.ActivePath); err == nil {
		t.Fatal("symlinked candidate was installed")
	}
	st := ReadReloadStatus(runDir)
	if st == nil || st.OK || !strings.Contains(st.Error, "not a regular file") {
		t.Fatalf("status = %+v, want refusal", st)
	}
}
