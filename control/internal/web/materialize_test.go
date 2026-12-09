// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/state"
)

// TestConcurrentMaterializeLeavesCompleteFiles runs 50 materialisations of
// the same station at once, as HTTP handlers and the job worker can, and
// checks every generated file is complete and current.
func TestConcurrentMaterializeLeavesCompleteFiles(t *testing.T) {
	store, err := state.Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.CreateStation(state.CreateStationInput{
		Slug: "concurrent", Name: "Concurrent", Timezone: "UTC", DSPPreset: "classical",
	})
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()

	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := MaterializeStationArtifacts(store, *created, runDir); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("MaterializeStationArtifacts: %v", err)
	}

	stDir := filepath.Join(runDir, "stations", "concurrent")
	raw, err := os.ReadFile(filepath.Join(stDir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap state.EngineSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("snapshot.json is not valid JSON (truncated?): %v", err)
	}
	if snap.StationSlug != "concurrent" {
		t.Fatalf("snapshot slug %q", snap.StationSlug)
	}
	for _, name := range []string{"icecast.xml", filepath.Join("public", "podcast.xml")} {
		fi, err := os.Stat(filepath.Join(stDir, name))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("%s missing or empty: %v", name, err)
		}
	}
	leftovers, _ := filepath.Glob(filepath.Join(stDir, ".*.tmp"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}
