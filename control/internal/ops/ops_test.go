// SPDX-License-Identifier: GPL-3.0-only

package ops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
)

func TestCreateAndVerifyPlatformBackup(t *testing.T) {
	dataDir := t.TempDir()
	outDir := t.TempDir()

	_ = os.WriteFile(filepath.Join(dataDir, "platform_state.json"), []byte(`{"lifecycle":"OWNED"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "OWNED.lock"), []byte("2026-12-08T00:00:00Z\n"), 0o440)

	archive := filepath.Join(outDir, "shostakovich-backup.tar.gz")
	sum, err := CreatePlatformBackup(dataDir, archive)
	if err != nil || len(sum) != 64 {
		t.Fatalf("CreatePlatformBackup failed: sum=%q err=%v", sum, err)
	}

	entries, err := VerifyPlatformBackup(archive)
	if err != nil || len(entries) != 2 {
		t.Fatalf("VerifyPlatformBackup unexpected entries=%v err=%v", entries, err)
	}
}

func TestDryRunImportStationJSONMapsClassicalToAlbumShuffleAndFlagsLiquidsoap(t *testing.T) {
	sample := []byte(`{
		"name": "Symphony Hall",
		"short_name": "symphony_hall",
		"genre": "Classical & Opera",
		"enable_hls": true,
		"backend_config": {
			"stereo_tool_license_key": "proprietary-xyz",
			"custom_config": "map_metadata(rewrite, radio)"
		},
		"playlists": [
			{
				"name": "Verdi Operas",
				"order": "shuffle",
				"weight": 15,
				"is_enabled": true,
				"folders": ["Verdi/Aida", "Verdi/Otello"]
			}
		]
	}`)

	plan, err := DryRunImportStationJSON(sample)
	if err != nil {
		t.Fatal(err)
	}
	if plan.SuggestedSlug != "symphony-hall" || plan.SuggestedDSPPreset != "classical" {
		t.Fatalf("unexpected plan header: %+v", plan)
	}
	if len(plan.MappedPlaylists) != 1 || plan.MappedPlaylists[0].PlayMode != playlist.ModeAlbumShuffle {
		t.Fatalf("expected Classical playlist to map to album_shuffle, got %+v", plan.MappedPlaylists)
	}
	if len(plan.Warnings) < 2 || len(plan.DetectedLiquidsoapSlts) != 1 {
		t.Fatalf("expected Stereo Tool + custom Liquidsoap warnings, got %+v", plan.Warnings)
	}
}
