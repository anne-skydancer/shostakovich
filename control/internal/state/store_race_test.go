// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestStationGettersReturnIndependentCopies runs cue edits and analysis
// reports against the store while other goroutines read the station, scan
// its catalogue, and modify the copies they were handed. Run with -race:
// before Station.Clone the getters shared the MediaAnalysis map with the
// store, and Go aborted with "concurrent map read and map write".
func TestStationGettersReturnIndependentCopies(t *testing.T) {
	st, err := Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateStation(CreateStationInput{
		Slug: "race", Name: "Race", Timezone: "UTC", DSPPreset: "classical",
	})
	if err != nil {
		t.Fatalf("CreateStation: %v", err)
	}
	albumDir := filepath.Join(created.MediaDir, "Composer", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		if err := os.WriteFile(filepath.Join(albumDir, fmt.Sprintf("%02d.flac", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	seedIn, seedOut := uint64(0), uint64(48_000)
	if _, err := st.SetMediaCueOverlay("race", "Composer/Album/01.flac", &seedIn, &seedOut, nil); err != nil {
		t.Fatalf("seed SetMediaCueOverlay: %v", err)
	}

	const iterations = 200
	var wg sync.WaitGroup
	wg.Add(4)

	go func() { // writer: cue overlays
		defer wg.Done()
		for i := range iterations {
			in := uint64(i)
			out := uint64(i + 48_000)
			if _, err := st.SetMediaCueOverlay("race", fmt.Sprintf("Composer/Album/%02d.flac", i%4+1), &in, &out, nil); err != nil {
				t.Errorf("SetMediaCueOverlay: %v", err)
				return
			}
		}
	}()
	go func() { // writer: analysis reports
		defer wg.Done()
		report := []byte(`{"albums":[{"relative_dir":"Composer/Album","tracks":[{"relative_path":"Composer/Album/01.flac","true_peak_dbfs":-1.0,"duration_frames_48k":48000}]}]}`)
		for range iterations {
			if _, _, _, err := st.ApplyLibraryAnalysisReport("race", report); err != nil {
				t.Errorf("ApplyLibraryAnalysisReport: %v", err)
				return
			}
		}
	}()
	go func() { // reader: catalogue scans (reads MediaAnalysis outside the lock)
		defer wg.Done()
		for range iterations {
			if _, err := st.ScanStationCatalog("race"); err != nil {
				t.Errorf("ScanStationCatalog: %v", err)
				return
			}
		}
	}()
	go func() { // reader that modifies its own copies
		defer wg.Done()
		for i := range iterations {
			got, err := st.GetStation("race")
			if err != nil {
				t.Errorf("GetStation: %v", err)
				return
			}
			got.MediaAnalysis[fmt.Sprintf("caller-%d", i)] = MediaAnalysisEntry{}
			got.Mounts = append(got.Mounts[:0], MountConfig{MountPath: "/mutated"})
			for _, ls := range st.ListStations() {
				if ls.MediaAnalysis != nil {
					ls.MediaAnalysis["caller"] = MediaAnalysisEntry{}
				}
			}
		}
	}()
	wg.Wait()

	final, err := st.GetStation("race")
	if err != nil {
		t.Fatal(err)
	}
	for k := range final.MediaAnalysis {
		if len(k) >= 6 && k[:6] == "caller" {
			t.Fatalf("caller modification %q leaked into the store", k)
		}
	}
	for _, m := range final.Mounts {
		if m.MountPath == "/mutated" {
			t.Fatal("caller modification of Mounts leaked into the store")
		}
	}
}
