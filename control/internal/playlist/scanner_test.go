// SPDX-License-Identifier: GPL-3.0-only

package playlist

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDiscAndTrackFromFilenameVariations(t *testing.T) {
	cases := []struct {
		filename string
		wantDisc int
		hasDisc  bool
		wantTrk  int
		wantName string
	}{
		{"1-01 Prelude.flac", 1, true, 1, "Prelude"},
		{"1 - 01 Prelude.flac", 1, true, 1, "Prelude"},
		{"02 - 04 - Act III Nile Scene.flac", 2, true, 4, "Act III Nile Scene"},
		{"2 – 03 – Celeste Aida.flac", 2, true, 3, "Celeste Aida"},
		{"CD1 - 02 Se quel guerrier io fossi.mp3", 1, true, 2, "Se quel guerrier io fossi"},
		{"Disc 2 - 01 O patria mia.ogg", 2, true, 1, "O patria mia"},
		{"1.05. Gloria all'Egitto.flac", 1, true, 5, "Gloria all'Egitto"},
		{"01 - Innuendo.flac", 1, false, 1, "Innuendo"},
		{"12 The Show Must Go On.mp3", 1, false, 12, "The Show Must Go On"},
	}

	for _, tc := range cases {
		got := ParseDiscAndTrackFromFilename(tc.filename)
		if got.HasExplicitDisc != tc.hasDisc || got.DiscNumber != tc.wantDisc || got.TrackNumber != tc.wantTrk || got.CleanTitle != tc.wantName {
			t.Fatalf("ParseDiscAndTrackFromFilename(%q) = %+v, want disc=%d (explicit=%v) trk=%d title=%q",
				tc.filename, got, tc.wantDisc, tc.hasDisc, tc.wantTrk, tc.wantName)
		}
	}
}

func TestMultiDiscSingleFolderNeverInterleavesDisc1AndDisc2(t *testing.T) {
	tmp := t.TempDir()
	aidaDir := filepath.Join(tmp, "Verdi", "Aida")
	innuendoDir := filepath.Join(tmp, "Queen", "Innuendo")
	if err := os.MkdirAll(aidaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(innuendoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Mix "1 - 01" (with spaces around hyphen) and "2-01" (compact hyphen) inside the same Aida folder!
	aidaFiles := []string{
		"2 - 02 La fatal pietra.flac",
		"1 - 02 Celeste Aida.flac",
		"2-01 O patria mia.flac",
		"1-01 Prelude.flac",
	}
	for _, f := range aidaFiles {
		if err := os.WriteFile(filepath.Join(aidaDir, f), []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	queenFiles := []string{
		"02 - I'm Going Slightly Mad.flac",
		"01 - Innuendo.flac",
	}
	for _, f := range queenFiles {
		if err := os.WriteFile(filepath.Join(innuendoDir, f), []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cat := ScanLibraryHierarchy([]StorageRoot{{Name: "main", Path: tmp}})
	if len(cat.Albums) != 2 {
		t.Fatalf("expected 2 albums, got %d", len(cat.Albums))
	}

	// Sorted album keys: "main:Queen/Innuendo", "main:Verdi/Aida"
	queen := cat.Albums[0]
	if queen.ArtistFolder != "Queen" || queen.AlbumFolder != "Innuendo" || len(queen.Tracks) != 2 {
		t.Fatalf("unexpected Queen album: %+v", queen)
	}
	if queen.Tracks[0].Title != "Innuendo" || queen.Tracks[1].Title != "I'm Going Slightly Mad" {
		t.Fatalf("unexpected Queen track order: %+v", queen.Tracks)
	}

	aida := cat.Albums[1]
	if aida.ArtistFolder != "Verdi" || aida.AlbumFolder != "Aida" || len(aida.Tracks) != 4 {
		t.Fatalf("unexpected Aida album: %+v", aida)
	}
	wantTitles := []string{"Prelude", "Celeste Aida", "O patria mia", "La fatal pietra"}
	wantDiscs := []int{1, 1, 2, 2}
	for i, want := range wantTitles {
		if aida.Tracks[i].Title != want || aida.Tracks[i].DiscNumber != wantDiscs[i] {
			t.Fatalf("Aida track[%d] = disc %d %q, want disc %d %q",
				i, aida.Tracks[i].DiscNumber, aida.Tracks[i].Title, wantDiscs[i], want)
		}
	}
}
