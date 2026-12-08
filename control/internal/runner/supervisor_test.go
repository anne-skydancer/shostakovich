// SPDX-License-Identifier: GPL-3.0-only

package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReconcileDiscoversMaterializedStations(t *testing.T) {
	runDir := t.TempDir()
	stDir := filepath.Join(runDir, "stations", "symphony")
	if err := os.MkdirAll(stDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stDir, "snapshot.json"), []byte(`{}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stDir, "icecast.xml"), []byte(`<icecast/>`), 0o600); err != nil {
		t.Fatal(err)
	}

	sup := NewSupervisor(Config{RuntimeDir: runDir})
	defer sup.Shutdown()

	if err := sup.ReconcileOnce(context.Background(), false); err != nil {
		t.Fatalf("ReconcileOnce: %v", err)
	}
	slugs := sup.ActiveStationSlugs()
	if len(slugs) != 1 || slugs[0] != "symphony" {
		t.Fatalf("expected [symphony], got %v", slugs)
	}
}
