// SPDX-License-Identifier: GPL-3.0-only

package playlist

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

func sampleClassicalAndRockCatalog() LibraryCatalog {
	return LibraryCatalog{
		Albums: []AlbumFolder{
			{
				AlbumKey:     "main:Mozart/Symphony 41",
				StorageName:  "main",
				RelativeDir:  "Mozart/Symphony 41",
				ArtistFolder: "Mozart",
				AlbumFolder:  "Symphony 41",
				Artist:       "Wolfgang Amadeus Mozart",
				Composer:     "Mozart",
				AlbumTitle:   "Symphony No. 41 Jupiter",
				Tracks: []TrackEntry{
					{MediaID: 1, StorageName: "main", RelativePath: "Mozart/Symphony 41/01 Allegro.flac", FilePath: "/media/Mozart/Symphony 41/01 Allegro.flac", Title: "Allegro vivace", Artist: "Mozart", Composer: "Mozart", Album: "Symphony No. 41", DiscNumber: 1, TrackNumber: 1},
					{MediaID: 2, StorageName: "main", RelativePath: "Mozart/Symphony 41/02 Andante.flac", FilePath: "/media/Mozart/Symphony 41/02 Andante.flac", Title: "Andante cantabile", Artist: "Mozart", Composer: "Mozart", Album: "Symphony No. 41", DiscNumber: 1, TrackNumber: 2},
				},
			},
			{
				AlbumKey:     "main:Verdi/Aida",
				StorageName:  "main",
				RelativeDir:  "Verdi/Aida",
				ArtistFolder: "Verdi",
				AlbumFolder:  "Aida",
				Artist:       "Giuseppe Verdi",
				Composer:     "Verdi",
				AlbumTitle:   "Aida",
				Tracks: []TrackEntry{
					{MediaID: 3, StorageName: "main", RelativePath: "Verdi/Aida/1 - 01 Prelude.flac", FilePath: "/media/Verdi/Aida/1 - 01 Prelude.flac", Title: "Prelude", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Aida", DiscNumber: 1, TrackNumber: 1},
					{MediaID: 4, StorageName: "main", RelativePath: "Verdi/Aida/1 - 02 Celeste Aida.flac", FilePath: "/media/Verdi/Aida/1 - 02 Celeste Aida.flac", Title: "Celeste Aida", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Aida", DiscNumber: 1, TrackNumber: 2},
					{MediaID: 5, StorageName: "main", RelativePath: "Verdi/Aida/2-01 O patria mia.flac", FilePath: "/media/Verdi/Aida/2-01 O patria mia.flac", Title: "O patria mia", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Aida", DiscNumber: 2, TrackNumber: 1},
				},
			},
			{
				AlbumKey:     "main:Verdi/Otello",
				StorageName:  "main",
				RelativeDir:  "Verdi/Otello",
				ArtistFolder: "Verdi",
				AlbumFolder:  "Otello",
				Artist:       "Giuseppe Verdi",
				Composer:     "Verdi",
				AlbumTitle:   "Otello",
				Tracks: []TrackEntry{
					{MediaID: 6, StorageName: "main", RelativePath: "Verdi/Otello/1-01 Esultate.flac", FilePath: "/media/Verdi/Otello/1-01 Esultate.flac", Title: "Esultate!", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Otello", DiscNumber: 1, TrackNumber: 1},
					{MediaID: 7, StorageName: "main", RelativePath: "Verdi/Otello/2 - 01 Ave Maria.flac", FilePath: "/media/Verdi/Otello/2 - 01 Ave Maria.flac", Title: "Ave Maria", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Otello", DiscNumber: 2, TrackNumber: 1},
				},
			},
			{
				AlbumKey:     "main:Verdi/Rigoletto",
				StorageName:  "main",
				RelativeDir:  "Verdi/Rigoletto",
				ArtistFolder: "Verdi",
				AlbumFolder:  "Rigoletto",
				Artist:       "Giuseppe Verdi",
				Composer:     "Verdi",
				AlbumTitle:   "Rigoletto",
				Tracks: []TrackEntry{
					{MediaID: 8, StorageName: "main", RelativePath: "Verdi/Rigoletto/01 Preludio.flac", FilePath: "/media/Verdi/Rigoletto/01 Preludio.flac", Title: "Preludio", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Rigoletto", DiscNumber: 1, TrackNumber: 1},
					{MediaID: 9, StorageName: "main", RelativePath: "Verdi/Rigoletto/02 La donna e mobile.flac", FilePath: "/media/Verdi/Rigoletto/02 La donna e mobile.flac", Title: "La donna e mobile", Artist: "Giuseppe Verdi", Composer: "Verdi", Album: "Rigoletto", DiscNumber: 1, TrackNumber: 2},
				},
			},
			{
				AlbumKey:     "main:StationIDs/Default",
				StorageName:  "main",
				RelativeDir:  "StationIDs/Default",
				ArtistFolder: "StationIDs",
				AlbumFolder:  "Default",
				Artist:       "Station ID",
				AlbumTitle:   "IDs",
				Tracks: []TrackEntry{
					{MediaID: 10, StorageName: "main", RelativePath: "StationIDs/Default/01 ID.flac", FilePath: "/media/StationIDs/Default/01 ID.flac", Title: "Top of Hour ID", Artist: "Station ID", Album: "IDs", DiscNumber: 1, TrackNumber: 1},
				},
			},
		},
	}
}

func TestAllVerdiSpecialAlbumShuffleExhaustsAllOperasWithoutDeadAirOrMidAlbumJingle(t *testing.T) {
	cat := sampleClassicalAndRockCatalog()

	// Dedicated "All-Verdi Sunday Opera Special":
	// Even with AvoidSameArtistMinutes = 120 left on, zero-dead-air relaxation must
	// cleanly cycle through all 3 Verdi operas (Aida, Otello, Rigoletto) as complete
	// atomic album units without repeating any opera before all 3 have aired, and
	// jingles must NEVER split an opera mid-play!
	verdiSpecial := Playlist{
		ID:                     10,
		Name:                   "All-Verdi Opera Special",
		IsEnabled:              true,
		PlayMode:               ModeAlbumShuffle,
		Priority:               20,
		Weight:                 10,
		InterAlbumPauseMs:      3000,
		AvoidSameAlbumMinutes:  1440,
		AvoidSameArtistMinutes: 120,
		AvoidSameComposer:      false,
		Scopes: []PlaylistScope{
			{ArtistFolder: "Verdi"},
		},
	}
	general := Playlist{
		ID:        1,
		Name:      "General Classical",
		IsEnabled: true,
		PlayMode:  ModeAlbumShuffle,
		Priority:  10, // Lower priority than All-Verdi (20) -> strictly superseded!
		Weight:    10,
		Scopes: []PlaylistScope{
			{ArtistFolder: "StationIDs", IsExclude: true},
		},
	}
	jingles := Playlist{
		ID:                99,
		Name:              "Station IDs",
		IsEnabled:         true,
		PlayMode:          ModeTrackSequential,
		IsJingle:          true,
		JingleEveryNUnits: 2,
		Scopes: []PlaylistScope{
			{ArtistFolder: "StationIDs"},
		},
	}

	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewSource(42))
	units := PlanBroadcastUnits(cat, []Playlist{general, verdiSpecial, jingles}, nil, now, "UTC", 4, rng)

	if len(units) != 4 {
		t.Fatalf("expected 4 planned units (3 Verdi albums + 1 inter-album jingle after album #2), got %d", len(units))
	}

	seenAlbums := make(map[string]bool)
	for idx, u := range units {
		if idx == 2 {
			if u.Kind != "intermission" {
				t.Fatalf("expected unit[2] between album #2 and album #3 to be intermission, got %+v", u)
			}
			continue
		}
		if u.PlaylistName != "All-Verdi Opera Special" {
			t.Fatalf("strict priority violated: expected All-Verdi Opera Special (prio 20), got %q", u.PlaylistName)
		}
		if u.Kind != "album" || u.PauseAfterMs != 3000 {
			t.Fatalf("expected whole album unit with 3000ms inter-album pause, got %+v", u)
		}
		if seenAlbums[u.AlbumKey] {
			t.Fatalf("album deck exhaustion violated: repeated %q before all 3 Verdi operas aired!", u.AlbumKey)
		}
		seenAlbums[u.AlbumKey] = true

		// Verify tracks inside Aida stay in strict Disc 1 -> Disc 2 sequential order!
		if u.AlbumKey == "main:Verdi/Aida" {
			if len(u.Tracks) != 3 ||
				u.Tracks[0].Title != "Prelude" ||
				u.Tracks[1].Title != "Celeste Aida" ||
				u.Tracks[2].Title != "O patria mia" {
				t.Fatalf("Aida tracks out of order or incomplete: %+v", u.Tracks)
			}
		}
	}
	if len(seenAlbums) != 3 {
		t.Fatalf("expected all 3 distinct Verdi operas across 3 album slots, got %v", seenAlbums)
	}
}

func TestScheduleRecurrenceOvernightBiweeklyAndMonthlyNthWeekday(t *testing.T) {
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		// Fallback fixed zone if tzdata is stripped in minimal test env
		rome = time.FixedZone("CET", 3600)
	}

	// 1. Overnight Friday night show: Fri 22:00 -> Sat 02:00
	overnightFri := ScheduleRule{
		RecurrenceKind: RecurrenceWeekly,
		StartTimeLocal: "22:00",
		EndTimeLocal:   "02:00",
		DaysOfWeekMask: 1 << uint(time.Friday),
	}
	fri23 := time.Date(2026, 12, 11, 23, 30, 0, 0, rome) // Friday 23:30 -> active
	sat01 := time.Date(2026, 12, 12, 1, 15, 0, 0, rome)  // Saturday 01:15 (from Friday night!) -> active
	sat23 := time.Date(2026, 12, 12, 23, 0, 0, 0, rome)  // Saturday 23:00 -> inactive
	if !overnightFri.IsActiveAt(fri23, rome) {
		t.Fatal("expected Friday 23:30 to match Friday 22:00-02:00")
	}
	if !overnightFri.IsActiveAt(sat01, rome) {
		t.Fatal("expected Saturday 01:15 to match Friday 22:00-02:00 overnight window")
	}
	if overnightFri.IsActiveAt(sat23, rome) {
		t.Fatal("expected Saturday 23:00 NOT to match Friday-only overnight window")
	}

	// 2. First Sunday of the month matinee: 14:00 -> 18:00
	firstSunday := ScheduleRule{
		RecurrenceKind: RecurrenceMonthlyNthWeekday,
		StartTimeLocal: "14:00",
		EndTimeLocal:   "18:00",
		DaysOfWeekMask: 1 << uint(time.Sunday),
		NthWeekday:     1,
	}
	dec6Sun := time.Date(2026, 12, 6, 15, 0, 0, 0, rome)   // 1st Sunday of Dec 2026 -> active
	dec13Sun := time.Date(2026, 12, 13, 15, 0, 0, 0, rome) // 2nd Sunday of Dec 2026 -> inactive
	if !firstSunday.IsActiveAt(dec6Sun, rome) {
		t.Fatal("expected 2026-12-06 15:00 to match 1st Sunday matinee")
	}
	if firstSunday.IsActiveAt(dec13Sun, rome) {
		t.Fatal("expected 2026-12-13 15:00 NOT to match 1st Sunday matinee")
	}

	// 3. Biweekly (every 2 weeks) anchored on 2026-12-07
	biweeklyMon := ScheduleRule{
		RecurrenceKind: RecurrenceWeekly,
		StartTimeLocal: "20:00",
		EndTimeLocal:   "22:00",
		DaysOfWeekMask: 1 << uint(time.Monday),
		WeekInterval:   2,
		StartDate:      "2026-12-07",
	}
	wk0 := time.Date(2026, 12, 7, 20, 30, 0, 0, rome)
	wk1 := time.Date(2026, 12, 14, 20, 30, 0, 0, rome)
	wk2 := time.Date(2026, 12, 21, 20, 30, 0, 0, rome)
	if !biweeklyMon.IsActiveAt(wk0, rome) || biweeklyMon.IsActiveAt(wk1, rome) || !biweeklyMon.IsActiveAt(wk2, rome) {
		t.Fatal("biweekly Monday recurrence failed across weeks 0, 1, 2")
	}
}

func TestRandomTracksEnforcesDeckCycleAndNeverRepeatsBackToBack(t *testing.T) {
	cat := sampleClassicalAndRockCatalog()
	randomTracks := Playlist{
		ID:                     50,
		Name:                   "Random Tracks Rotation",
		IsEnabled:              true,
		PlayMode:               ModeTrackShuffle,
		Priority:               10,
		Weight:                 10,
		AvoidSameTrackMinutes:  180,
		AvoidSameArtistMinutes: 0,
	}

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewSource(7))
	units := PlanBroadcastUnits(cat, []Playlist{randomTracks}, nil, now, "UTC", 30, rng)
	if len(units) != 30 {
		t.Fatalf("expected 30 planned units, got %d", len(units))
	}

	// First 10 draws across a 10-track catalog must exhaust all 10 distinct tracks (deck cycle),
	// and no two consecutive units across all 30 draws may ever repeat the same track.
	firstCycle := make(map[string]bool)
	for i, u := range units {
		if i < 10 {
			firstCycle[u.UnitID] = true
		}
		if i > 0 && units[i].UnitID == units[i-1].UnitID {
			t.Fatalf("back-to-back track repeat at index %d: %s", i, u.UnitID)
		}
	}
	if len(firstCycle) != 10 {
		t.Fatalf("expected full 10-track deck cycle before any repeat, got %d distinct tracks", len(firstCycle))
	}
}

func TestCuratedPlaylistTrackPathsPreservesOperatorProgramOrder(t *testing.T) {
	cat := sampleClassicalAndRockCatalog()
	curated := Playlist{
		ID:        60,
		Name:      "Evening Concert Program",
		IsEnabled: true,
		PlayMode:  ModeTrackSequential,
		Priority:  95,
		Weight:    10,
		TrackPaths: []string{
			"StationIDs/Default/01 ID.flac",
			"Verdi/Aida/1 - 01 Prelude.flac",
			"Verdi/Rigoletto/01 Preludio.flac",
		},
	}

	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	units := PlanBroadcastUnits(cat, []Playlist{curated}, nil, now, "UTC", 3, nil)
	if len(units) != 3 {
		t.Fatalf("expected 3 curated units, got %d", len(units))
	}
	if units[0].Tracks[0].Title != "Top of Hour ID" {
		t.Fatalf("unexpected 1st curated track: %+v", units[0].Tracks[0])
	}
	if !strings.Contains(units[1].Tracks[0].FilePath, "Aida") || !strings.Contains(units[2].Tracks[0].FilePath, "Rigoletto") {
		t.Fatalf("curated sequence out of order: %+v, %+v", units[1].Tracks[0], units[2].Tracks[0])
	}
}

func TestLibrarySelectionListWithRandomAlbumsPreservesDistinctAlbumBroadcastUnits(t *testing.T) {
	cat := sampleClassicalAndRockCatalog()
	// Operator ticks two whole albums in the Library Selection List (Mozart Symphony 41 + Verdi Otello)
	// and chooses Random Albums: they must air as two distinct whole-album Broadcast Units!
	listAlbums := Playlist{
		ID:        70,
		Name:      "Selected Masterworks",
		IsEnabled: true,
		PlayMode:  ModeAlbumShuffle,
		Priority:  80,
		Weight:    10,
		TrackPaths: []string{
			"Mozart/Symphony 41/02 Andante.flac",
			"Mozart/Symphony 41/01 Allegro.flac",
			"Verdi/Otello/2 - 01 Ave Maria.flac",
			"Verdi/Otello/1-01 Esultate.flac",
		},
	}
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewSource(42))
	units := PlanBroadcastUnits(cat, []Playlist{listAlbums}, nil, now, "UTC", 2, rng)
	if len(units) != 2 {
		t.Fatalf("expected 2 distinct album units, got %d", len(units))
	}
	if units[0].AlbumKey == units[1].AlbumKey {
		t.Fatalf("expected deck cycle across both selected albums, got duplicate %s", units[0].AlbumKey)
	}
	for _, u := range units {
		if len(u.Tracks) != 2 {
			t.Fatalf("expected 2 ordered tracks in album unit %s, got %+v", u.AlbumKey, u.Tracks)
		}
		if u.AlbumKey == "main:Verdi/Otello" && (u.Tracks[0].DiscNumber != 1 || u.Tracks[1].DiscNumber != 2) {
			t.Fatalf("expected multi-disc ordering preserved inside Otello unit, got %+v", u.Tracks)
		}
	}
}
