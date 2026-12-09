// SPDX-License-Identifier: GPL-3.0-only

package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveIcecastBinFallsBackToIcecast2(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable scripts")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "icecast2")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	got, err := ResolveIcecastBin("")
	if err != nil || got != fake {
		t.Fatalf("ResolveIcecastBin(\"\") = %q, %v; want %q", got, err, fake)
	}
	got, err = ResolveIcecastBin("icecast")
	if err != nil || got != fake {
		t.Fatalf("ResolveIcecastBin(\"icecast\") = %q, %v; want fallback %q", got, err, fake)
	}
	if got, _ := ResolveIcecastBin("/opt/icecast/bin/icecast"); got != "/opt/icecast/bin/icecast" {
		t.Fatalf("explicit path not kept: %q", got)
	}

	t.Setenv("PATH", t.TempDir())
	if _, err := ResolveIcecastBin(""); err == nil {
		t.Fatal("expected an error when no Icecast is installed")
	}
}
