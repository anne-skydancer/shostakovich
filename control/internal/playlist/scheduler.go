// SPDX-License-Identifier: GPL-3.0-only

package playlist

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// PlayMode defines the Broadcast-Unit granularity and ordering for a playlist.
type PlayMode string

const (
	ModeTrackShuffle    PlayMode = "track_shuffle"
	ModeAlbumShuffle    PlayMode = "album_shuffle"
	ModeTrackSequential PlayMode = "track_sequential"
	ModeAlbumSequential PlayMode = "album_sequential"
)

// RecurrenceKind defines how a ScheduleRule repeats in the station's IANA timezone.
type RecurrenceKind string

const (
	RecurrenceDaily             RecurrenceKind = "daily"
	RecurrenceWeekly            RecurrenceKind = "weekly"
	RecurrenceMonthlyNthWeekday RecurrenceKind = "monthly_nth_weekday"
	RecurrenceMonthlyDay        RecurrenceKind = "monthly_day"
	RecurrenceOnce              RecurrenceKind = "once"
)

// PlaylistScope dynamically binds (or excludes) a Storage -> Artist -> Album subtree.
type PlaylistScope struct {
	StorageName  string `json:"storage_name,omitempty"`  // "" = any storage root
	ArtistFolder string `json:"artist_folder,omitempty"` // "" = any artist folder
	AlbumFolder  string `json:"album_folder,omitempty"`  // "" = any album folder
	IsExclude    bool   `json:"is_exclude,omitempty"`
}

// ScheduleRule defines a timezone-aware recurring window for a Playlist.
type ScheduleRule struct {
	RecurrenceKind  RecurrenceKind `json:"recurrence_kind"`             // "daily", "weekly", "monthly_nth_weekday", "monthly_day", "once"
	StartTimeLocal  string         `json:"start_time_local"`            // "HH:MM" (24-hour local station clock)
	EndTimeLocal    string         `json:"end_time_local"`              // "HH:MM" (if <= StartTimeLocal, crosses midnight into next day)
	DaysOfWeekMask  uint8          `json:"days_of_week_mask,omitempty"` // bit 0=Sun, 1=Mon .. 6=Sat; 0 or 127 = all days
	WeekInterval    int            `json:"week_interval,omitempty"`     // >=1 (e.g. 2 for biweekly anchored at StartDate)
	NthWeekday      int            `json:"nth_weekday,omitempty"`       // 1..5 or -1 (last weekday of month)
	DayOfMonth      int            `json:"day_of_month,omitempty"`      // 1..31
	StartDate       string         `json:"start_date,omitempty"`        // optional "YYYY-MM-DD"
	EndDate         string         `json:"end_date,omitempty"`          // optional "YYYY-MM-DD"
}

// Playlist represents a Broadcast-Unit playlist with priority tier, weight,
// storage-tree scopes, anti-repeat cooldowns, and recurring schedule windows.
type Playlist struct {
	ID                         int64           `json:"id"`
	Name                       string          `json:"name"`
	IsEnabled                  bool            `json:"is_enabled"`
	PlayMode                   PlayMode        `json:"play_mode"`
	Priority                   int             `json:"priority"` // 1..100; highest active tier wins 100%
	Weight                     int             `json:"weight"`   // 1..100; proportional share within equal priority tier
	IsJingle                   bool            `json:"is_jingle,omitempty"`
	JingleEveryNUnits          int             `json:"jingle_every_n_units,omitempty"`
	InterAlbumPauseMs          uint32          `json:"inter_album_pause_ms"`
	AllowMidAlbumIntermissions bool            `json:"allow_mid_album_intermissions"`
	AvoidSameTrackMinutes      int             `json:"avoid_same_track_minutes"`
	AvoidSameAlbumMinutes      int             `json:"avoid_same_album_minutes"`
	AvoidSameArtistMinutes     int             `json:"avoid_same_artist_minutes"`
	AvoidSameComposer          bool            `json:"avoid_same_composer"`
	Scopes                     []PlaylistScope `json:"scopes,omitempty"`
	// TrackPaths lists explicitly curated track relative paths (e.g. "Verdi/Aida/1-01 Prelude.flac")
	// in operator-defined sequence. Can be used standalone for hand-curated shows or combined with Scopes.
	TrackPaths                 []string        `json:"track_paths,omitempty"`
	Schedules                  []ScheduleRule  `json:"schedules,omitempty"`
	SequentialCursor           int             `json:"sequential_cursor,omitempty"`
}

// PlayHistoryEntry records a recently aired track or album for anti-repeat cooldowns.
type PlayHistoryEntry struct {
	UnitKey     string    `json:"unit_key"`
	AlbumKey    string    `json:"album_key"`
	TrackPath   string    `json:"track_path,omitempty"`
	ArtistKey   string    `json:"artist_key"`
	ComposerKey string    `json:"composer_key,omitempty"`
	AiredAt     time.Time `json:"aired_at"`
}

// PlannedTrack mirrors Rust's QueuedTrack inside a BroadcastUnit.
type PlannedTrack struct {
	MediaID          uint64   `json:"media_id"`
	FilePath         string   `json:"file_path"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Album            string   `json:"album"`
	DiscNumber       int      `json:"disc_number"`
	TrackNumber      int      `json:"track_number"`
	TrackLUFS        *float32 `json:"track_lufs"`
	AlbumLUFS        *float32 `json:"album_lufs"`
	IsEncrypted      bool     `json:"is_encrypted"`
	IsClipped        bool     `json:"is_clipped"`
	ClippedPlayCount uint16   `json:"clipped_play_count"`
	CueInFrames48k   *uint64  `json:"cue_in_frames_48k,omitempty"`
	CueOutFrames48k  *uint64  `json:"cue_out_frames_48k,omitempty"`
	CrossfadeMs      *uint32  `json:"crossfade_ms,omitempty"`
}

// PlannedUnit is an indivisible Broadcast Unit (1 track in Track modes; an entire
// ordered album folder in Album modes). Schedule switches and jingles only occur
// between PlannedUnits—never cutting off a started album mid-work.
type PlannedUnit struct {
	UnitID                    string         `json:"unit_id"`
	Kind                      string         `json:"kind"` // "track", "album", "intermission"
	PlaylistID                int64          `json:"playlist_id"`
	PlaylistName              string         `json:"playlist_name"`
	AlbumKey                  string         `json:"album_key,omitempty"`
	ArtistKey                 string         `json:"artist_key,omitempty"`
	ComposerKey               string         `json:"composer_key,omitempty"`
	PauseAfterMs              uint32         `json:"pause_after_ms"`
	AllowMidUnitIntermissions bool           `json:"allow_mid_unit_intermissions"`
	Tracks                    []PlannedTrack `json:"tracks"`
}

// DefaultGeneralPlaylist constructs a sensible 24/7 default playlist covering the station's storage.
func DefaultGeneralPlaylist(mode PlayMode) Playlist {
	if mode == "" {
		mode = ModeTrackShuffle
	}
	var pauseMs uint32
	if mode == ModeAlbumShuffle || mode == ModeAlbumSequential {
		pauseMs = 2500
	}
	return Playlist{
		ID:                     1,
		Name:                   "General Rotation",
		IsEnabled:              true,
		PlayMode:               mode,
		Priority:               10,
		Weight:                 10,
		InterAlbumPauseMs:      pauseMs,
		AvoidSameTrackMinutes:  180,
		AvoidSameAlbumMinutes:  720,
		AvoidSameArtistMinutes: 60,
		AvoidSameComposer:      false,
	}
}

// IsActiveAt evaluates whether a ScheduleRule is active at `now` in `loc`.
func (r ScheduleRule) IsActiveAt(now time.Time, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	localNow := now.In(loc)
	startMin, ok1 := parseHHMM(r.StartTimeLocal)
	endMin, ok2 := parseHHMM(r.EndTimeLocal)
	if !ok1 || !ok2 {
		return false
	}

	curMin := localNow.Hour()*60 + localNow.Minute()
	anchorDate := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)

	switch {
	case startMin == endMin:
		// Full 24-hour day window (e.g. 00:00 -> 00:00)
	case startMin < endMin:
		// Same-day window (e.g. 18:00 -> 22:00)
		if curMin < startMin || curMin >= endMin {
			return false
		}
	default:
		// Overnight window crossing midnight (e.g. 22:00 -> 02:00)
		if curMin >= startMin {
			// Still on the evening anchor day
		} else if curMin < endMin {
			// After midnight: anchor to the previous calendar day when the show began
			anchorDate = anchorDate.AddDate(0, 0, -1)
		} else {
			return false
		}
	}

	return r.matchesAnchorDate(anchorDate)
}

func (r ScheduleRule) matchesAnchorDate(anchor time.Time) bool {
	dateStr := anchor.Format("2006-01-02")
	if r.StartDate != "" && dateStr < r.StartDate {
		return false
	}
	if r.EndDate != "" && dateStr > r.EndDate {
		return false
	}

	kind := r.RecurrenceKind
	if kind == "" {
		kind = RecurrenceWeekly
	}
	mask := r.DaysOfWeekMask
	if mask == 0 {
		mask = 0x7F
	}
	weekdayBit := uint8(1 << uint(anchor.Weekday()))

	switch kind {
	case RecurrenceDaily:
		return true
	case RecurrenceOnce:
		return r.StartDate != "" && dateStr == r.StartDate
	case RecurrenceWeekly:
		if (mask & weekdayBit) == 0 {
			return false
		}
		if r.WeekInterval > 1 && r.StartDate != "" {
			startParsed, err := time.ParseInLocation("2006-01-02", r.StartDate, anchor.Location())
			if err == nil {
				weeks := weeksBetweenISO(startParsed, anchor)
				if weeks < 0 || weeks%r.WeekInterval != 0 {
					return false
				}
			}
		}
		return true
	case RecurrenceMonthlyDay:
		return r.DayOfMonth >= 1 && anchor.Day() == r.DayOfMonth
	case RecurrenceMonthlyNthWeekday:
		if (mask & weekdayBit) == 0 {
			return false
		}
		if r.NthWeekday == -1 {
			// Last occurrence of this weekday in the month: adding 7 days lands in the next month.
			return anchor.AddDate(0, 0, 7).Month() != anchor.Month()
		}
		nth := (anchor.Day()-1)/7 + 1
		return r.NthWeekday >= 1 && nth == r.NthWeekday
	default:
		return false
	}
}

func weeksBetweenISO(start, target time.Time) int {
	// Normalize both dates to Monday 00:00 UTC to avoid DST 23h/25h day drift.
	sUTC := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	tUTC := time.Date(target.Year(), target.Month(), target.Day(), 0, 0, 0, 0, time.UTC)
	sOffset := (int(sUTC.Weekday()) + 6) % 7
	tOffset := (int(tUTC.Weekday()) + 6) % 7
	sMon := sUTC.AddDate(0, 0, -sOffset)
	tMon := tUTC.AddDate(0, 0, -tOffset)
	days := int(tMon.Sub(sMon) / (24 * time.Hour))
	return days / 7
}

func parseHHMM(s string) (int, bool) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return 0, false
	}
	var h, m int
	if _, err := fmt.Sscanf(parts[0]+":"+parts[1], "%d:%d", &h, &m); err != nil {
		return 0, false
	}
	if h == 24 && m == 0 {
		return 0, true
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// IsPlaylistActiveAt reports whether pl is enabled and either unscheduled (24/7)
// or has at least one ScheduleRule active at `now` in `loc`.
func IsPlaylistActiveAt(pl Playlist, now time.Time, loc *time.Location) bool {
	if !pl.IsEnabled {
		return false
	}
	if len(pl.Schedules) == 0 {
		return true
	}
	for _, r := range pl.Schedules {
		if r.IsActiveAt(now, loc) {
			return true
		}
	}
	return false
}

func isTrackPlayable(trk TrackEntry) bool {
	if trk.IsEncrypted {
		return false
	}
	if trk.IsClipped && trk.ClippedPlayCount >= 2 {
		return false
	}
	return true
}

// MatchingPlaylistAlbums resolves either dynamic folder Scopes or a Library Selection List
// (`TrackPaths`) for `pl` against `cat`, filtering out DRM-encrypted and quarantined clipped files.
// When `TrackPaths` are used with `ModeAlbumShuffle` or `ModeAlbumSequential`, selected tracks
// are grouped into their native `AlbumFolder` Broadcast Units (preserving multi-disc ordering and
// Album-LUFS); in Track modes, exact operator `TrackPaths` sequence is preserved.
func MatchingPlaylistAlbums(cat LibraryCatalog, pl Playlist) []AlbumFolder {
	if len(pl.TrackPaths) == 0 {
		return MatchingAlbums(cat, pl.Scopes)
	}

	type indexedTrack struct {
		alb AlbumFolder
		trk TrackEntry
	}
	byRel := make(map[string]indexedTrack)
	for _, alb := range cat.Albums {
		for _, t := range alb.Tracks {
			if isTrackPlayable(t) {
				byRel[strings.ToLower(t.RelativePath)] = indexedTrack{alb: alb, trk: t}
			}
		}
	}

	seenTrackRel := make(map[string]bool)
	if pl.PlayMode == ModeAlbumShuffle || pl.PlayMode == ModeAlbumSequential {
		var albumOrder []string
		grouped := make(map[string]*AlbumFolder)
		for _, rawRel := range pl.TrackPaths {
			norm := strings.ToLower(strings.Trim(strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/"), "/"))
			if norm == "" || seenTrackRel[norm] {
				continue
			}
			hit, ok := byRel[norm]
			if !ok {
				continue
			}
			seenTrackRel[norm] = true
			grp, exists := grouped[hit.alb.AlbumKey]
			if !exists {
				albCopy := hit.alb
				albCopy.Tracks = nil
				grouped[hit.alb.AlbumKey] = &albCopy
				albumOrder = append(albumOrder, hit.alb.AlbumKey)
				grp = &albCopy
			}
			grp.Tracks = append(grp.Tracks, hit.trk)
		}
		out := make([]AlbumFolder, 0, len(albumOrder))
		for _, key := range albumOrder {
			grp := grouped[key]
			sort.SliceStable(grp.Tracks, func(a, b int) bool {
				ta, tb := grp.Tracks[a], grp.Tracks[b]
				if ta.DiscNumber != tb.DiscNumber {
					return ta.DiscNumber < tb.DiscNumber
				}
				if ta.TrackNumber != tb.TrackNumber {
					return ta.TrackNumber < tb.TrackNumber
				}
				return ta.RelativePath < tb.RelativePath
			})
			out = append(out, *grp)
		}
		return out
	}

	var curatedTracks []TrackEntry
	var firstAlb AlbumFolder
	for _, rawRel := range pl.TrackPaths {
		norm := strings.ToLower(strings.Trim(strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/"), "/"))
		if norm == "" || seenTrackRel[norm] {
			continue
		}
		if hit, ok := byRel[norm]; ok {
			seenTrackRel[norm] = true
			if len(curatedTracks) == 0 {
				firstAlb = hit.alb
			}
			curatedTracks = append(curatedTracks, hit.trk)
		}
	}
	if len(curatedTracks) == 0 {
		return nil
	}
	return []AlbumFolder{
		{
			StorageName:  firstAlb.StorageName,
			AlbumKey:     fmt.Sprintf("curated:%d:%s", pl.ID, strings.ToLower(pl.Name)),
			ArtistFolder: firstAlb.ArtistFolder,
			AlbumFolder:  pl.Name,
			Artist:       firstAlb.Artist,
			Composer:     firstAlb.Composer,
			AlbumTitle:   pl.Name,
			AlbumLUFS:    firstAlb.AlbumLUFS,
			Tracks:       curatedTracks,
		},
	}
}

// MatchingAlbums filters catalog albums against a playlist's Storage -> Artist -> Album scopes.
func MatchingAlbums(cat LibraryCatalog, scopes []PlaylistScope) []AlbumFolder {
	var includes, excludes []PlaylistScope
	for _, sc := range scopes {
		if sc.IsExclude {
			excludes = append(excludes, sc)
		} else {
			includes = append(includes, sc)
		}
	}

	var out []AlbumFolder
	for _, alb := range cat.Albums {
		if len(includes) > 0 {
			matched := false
			for _, inc := range includes {
				if scopeMatchesAlbum(inc, alb) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		excluded := false
		for _, exc := range excludes {
			if scopeMatchesAlbum(exc, alb) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}

		// Keep only playable tracks (exclude DRM-encrypted and >2x clipped quarantined tracks).
		var playable []TrackEntry
		for _, trk := range alb.Tracks {
			if trk.IsEncrypted {
				continue
			}
			if trk.IsClipped && trk.ClippedPlayCount >= 2 {
				continue
			}
			playable = append(playable, trk)
		}
		if len(playable) == 0 {
			continue
		}
		albCopy := alb
		albCopy.Tracks = playable
		out = append(out, albCopy)
	}
	return out
}

func scopeMatchesAlbum(sc PlaylistScope, alb AlbumFolder) bool {
	if sc.StorageName != "" && !strings.EqualFold(sc.StorageName, alb.StorageName) {
		return false
	}
	if sc.ArtistFolder != "" && !strings.EqualFold(sc.ArtistFolder, alb.ArtistFolder) {
		return false
	}
	if sc.AlbumFolder != "" {
		cleanScope := strings.Trim(strings.ReplaceAll(sc.AlbumFolder, "\\", "/"), "/")
		cleanAlb := strings.Trim(alb.AlbumFolder, "/")
		if !strings.EqualFold(cleanScope, cleanAlb) &&
			!strings.HasPrefix(strings.ToLower(cleanAlb), strings.ToLower(cleanScope)+"/") {
			return false
		}
	}
	return true
}

// PlanBroadcastUnits generates `unitCount` autonomous Broadcast Units starting at `now`:
//   1. Filters active non-jingle playlists at each simulated unit timestamp.
//   2. Enforces strict Priority Tiers (highest active priority wins 100%).
//   3. Weighs equal-priority playlists proportionally by Weight.
//   4. Selects either a whole ordered AlbumFolder (Album Shuffle / Album Sequential)
//      or a single Track (Track Shuffle / Track Sequential) with anti-repeat cooldowns
//      and zero-dead-air relaxation.
//   5. Inserts jingle/station-ID intermission units strictly *between* Broadcast Units
//      (never mid-album!).
func PlanBroadcastUnits(
	cat LibraryCatalog,
	playlists []Playlist,
	history []PlayHistoryEntry,
	now time.Time,
	timezone string,
	unitCount int,
	rng *rand.Rand,
) []PlannedUnit {
	if unitCount <= 0 {
		return nil
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(now.UnixNano()))
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || timezone == "" {
		loc = time.UTC
	}

	// Copy playlists so sequential cursors advance across the lookahead plan cleanly.
	pls := make([]Playlist, len(playlists))
	copy(pls, playlists)
	if len(pls) == 0 {
		pls = []Playlist{DefaultGeneralPlaylist(ModeTrackShuffle)}
	}

	simHistory := make([]PlayHistoryEntry, len(history))
	copy(simHistory, history)

	simNow := now
	var units []PlannedUnit
	nonJingleUnitsEmitted := 0

	for len(units) < unitCount {
		// 1. Collect active non-jingle playlists with non-empty matching media.
		type candidatePlaylist struct {
			idx    int
			albums []AlbumFolder
		}
		var active []candidatePlaylist
		topPriority := -1

		for i := range pls {
			pl := pls[i]
			if pl.IsJingle || !IsPlaylistActiveAt(pl, simNow, loc) {
				continue
			}
			albs := MatchingPlaylistAlbums(cat, pl)
			if len(albs) == 0 {
				continue
			}
			prio := pl.Priority
			if prio <= 0 {
				prio = 10
			}
			if prio > topPriority {
				topPriority = prio
				active = []candidatePlaylist{{idx: i, albums: albs}}
			} else if prio == topPriority {
				active = append(active, candidatePlaylist{idx: i, albums: albs})
			}
		}

		if len(active) == 0 {
			break
		}

		// 2. Choose among equal-priority active playlists by Weight.
		chosen := active[0]
		if len(active) > 1 {
			totalWeight := 0
			for _, c := range active {
				w := pls[c.idx].Weight
				if w <= 0 {
					w = 1
				}
				totalWeight += w
			}
			pick := rng.Intn(totalWeight)
			acc := 0
			for _, c := range active {
				w := pls[c.idx].Weight
				if w <= 0 {
					w = 1
				}
				acc += w
				if pick < acc {
					chosen = c
					break
				}
			}
		}

		pl := &pls[chosen.idx]
		unit, estDuration := selectNextUnitFromPlaylist(pl, chosen.albums, simHistory, simNow, rng)
		if len(unit.Tracks) == 0 {
			break
		}

		units = append(units, unit)
		nonJingleUnitsEmitted++

		simHistory = append(simHistory, PlayHistoryEntry{
			UnitKey:     unit.UnitID,
			AlbumKey:    unit.AlbumKey,
			TrackPath:   unit.Tracks[0].FilePath,
			ArtistKey:   unit.ArtistKey,
			ComposerKey: unit.ComposerKey,
			AiredAt:     simNow,
		})
		simNow = simNow.Add(estDuration)

		// 3. Optional intermission/jingle firing strictly BETWEEN Broadcast Units (never mid-album!).
		if len(units) < unitCount {
			for i := range pls {
				jpl := &pls[i]
				if !jpl.IsJingle || !IsPlaylistActiveAt(*jpl, simNow, loc) {
					continue
				}
				every := jpl.JingleEveryNUnits
				if every <= 0 {
					every = 4
				}
				if nonJingleUnitsEmitted%every == 0 {
					jalbs := MatchingPlaylistAlbums(cat, *jpl)
					if len(jalbs) > 0 {
						junit, jdur := selectNextUnitFromPlaylist(jpl, jalbs, simHistory, simNow, rng)
						if len(junit.Tracks) > 0 {
							junit.Kind = "intermission"
							units = append(units, junit)
							simNow = simNow.Add(jdur)
							break
						}
					}
				}
			}
		}
	}

	return units
}

func selectNextUnitFromPlaylist(
	pl *Playlist,
	albums []AlbumFolder,
	history []PlayHistoryEntry,
	now time.Time,
	rng *rand.Rand,
) (PlannedUnit, time.Duration) {
	switch pl.PlayMode {
	case ModeAlbumShuffle:
		alb := pickAlbumWithAntiRepeat(pl, albums, history, now, rng)
		return buildAlbumUnit(pl, alb), time.Duration(len(alb.Tracks))*4*time.Minute + time.Duration(pl.InterAlbumPauseMs)*time.Millisecond

	case ModeAlbumSequential:
		alb := albums[pl.SequentialCursor%len(albums)]
		pl.SequentialCursor++
		return buildAlbumUnit(pl, alb), time.Duration(len(alb.Tracks))*4*time.Minute + time.Duration(pl.InterAlbumPauseMs)*time.Millisecond

	case ModeTrackSequential:
		var flat []trackWithAlbum
		for _, alb := range albums {
			for _, trk := range alb.Tracks {
				flat = append(flat, trackWithAlbum{alb: alb, trk: trk})
			}
		}
		item := flat[pl.SequentialCursor%len(flat)]
		pl.SequentialCursor++
		return buildTrackUnit(pl, item.alb, item.trk), 4 * time.Minute

	default: // ModeTrackShuffle
		var flat []trackWithAlbum
		for _, alb := range albums {
			for _, trk := range alb.Tracks {
				flat = append(flat, trackWithAlbum{alb: alb, trk: trk})
			}
		}
		item := pickTrackWithAntiRepeat(pl, flat, history, now, rng)
		return buildTrackUnit(pl, item.alb, item.trk), 4 * time.Minute
	}
}

type trackWithAlbum struct {
	alb AlbumFolder
	trk TrackEntry
}

func buildAlbumUnit(pl *Playlist, alb AlbumFolder) PlannedUnit {
	tracks := make([]PlannedTrack, 0, len(alb.Tracks))
	for _, t := range alb.Tracks {
		tracks = append(tracks, toPlannedTrack(t, alb.AlbumLUFS))
	}
	artistKey := normalizeKey(alb.Artist, alb.ArtistFolder)
	return PlannedUnit{
		UnitID:                    "album:" + alb.AlbumKey,
		Kind:                      "album",
		PlaylistID:                pl.ID,
		PlaylistName:              pl.Name,
		AlbumKey:                  alb.AlbumKey,
		ArtistKey:                 artistKey,
		ComposerKey:               normalizeKey(alb.Composer, ""),
		PauseAfterMs:              pl.InterAlbumPauseMs,
		AllowMidUnitIntermissions: pl.AllowMidAlbumIntermissions,
		Tracks:                    tracks,
	}
}

func buildTrackUnit(pl *Playlist, alb AlbumFolder, trk TrackEntry) PlannedUnit {
	artistKey := normalizeKey(trk.Artist, alb.ArtistFolder)
	return PlannedUnit{
		UnitID:                    "track:" + trk.StorageName + ":" + trk.RelativePath,
		Kind:                      "track",
		PlaylistID:                pl.ID,
		PlaylistName:              pl.Name,
		AlbumKey:                  alb.AlbumKey,
		ArtistKey:                 artistKey,
		ComposerKey:               normalizeKey(trk.Composer, alb.Composer),
		PauseAfterMs:              0,
		AllowMidUnitIntermissions: true,
		Tracks:                    []PlannedTrack{toPlannedTrack(trk, alb.AlbumLUFS)},
	}
}

func toPlannedTrack(t TrackEntry, fallbackAlbumLUFS *float32) PlannedTrack {
	albLUFS := t.AlbumLUFS
	if albLUFS == nil {
		albLUFS = fallbackAlbumLUFS
	}
	return PlannedTrack{
		MediaID:          t.MediaID,
		FilePath:         t.FilePath,
		Title:            t.Title,
		Artist:           t.Artist,
		Album:            t.Album,
		DiscNumber:       t.DiscNumber,
		TrackNumber:      t.TrackNumber,
		TrackLUFS:        t.TrackLUFS,
		AlbumLUFS:        albLUFS,
		IsEncrypted:      t.IsEncrypted,
		IsClipped:        t.IsClipped,
		ClippedPlayCount: t.ClippedPlayCount,
		CueInFrames48k:   t.CueInFrames48k,
		CueOutFrames48k:  t.CueOutFrames48k,
		CrossfadeMs:      t.CrossfadeMs,
	}
}

func normalizeKey(primary, fallback string) string {
	s := strings.TrimSpace(primary)
	if s == "" {
		s = strings.TrimSpace(fallback)
	}
	return strings.ToLower(s)
}

func pickAlbumWithAntiRepeat(
	pl *Playlist,
	albums []AlbumFolder,
	history []PlayHistoryEntry,
	now time.Time,
	rng *rand.Rand,
) AlbumFolder {
	if len(albums) == 1 {
		return albums[0]
	}

	albumCutoff := now.Add(-time.Duration(pl.AvoidSameAlbumMinutes) * time.Minute)
	artistCutoff := now.Add(-time.Duration(pl.AvoidSameArtistMinutes) * time.Minute)

	lastAlbumPlay := make(map[string]time.Time)
	lastArtistPlay := make(map[string]time.Time)
	lastComposerPlay := make(map[string]time.Time)
	var mostRecentArtist string

	for _, h := range history {
		if h.AlbumKey != "" && h.AiredAt.After(lastAlbumPlay[h.AlbumKey]) {
			lastAlbumPlay[h.AlbumKey] = h.AiredAt
		}
		if h.ArtistKey != "" && h.AiredAt.After(lastArtistPlay[h.ArtistKey]) {
			lastArtistPlay[h.ArtistKey] = h.AiredAt
		}
		if h.ComposerKey != "" && h.AiredAt.After(lastComposerPlay[h.ComposerKey]) {
			lastComposerPlay[h.ComposerKey] = h.AiredAt
		}
		mostRecentArtist = h.ArtistKey
	}

	// Tier 0: Unplayed/cooled-down album + artist cooldown + non-back-to-back artist + (optional) composer cooldown
	// Tier 1: Unplayed/cooled-down album + artist cooldown
	// Tier 2: Unplayed/cooled-down album (relaxes artist/composer for single-artist specials like All-Verdi!)
	for tier := 0; tier <= 2; tier++ {
		var unseenPool []AlbumFolder
		var cooledPool []AlbumFolder

		for _, alb := range albums {
			lastAlb := lastAlbumPlay[alb.AlbumKey]
			if !lastAlb.IsZero() && pl.AvoidSameAlbumMinutes > 0 && lastAlb.After(albumCutoff) {
				continue
			}

			artKey := normalizeKey(alb.Artist, alb.ArtistFolder)
			compKey := normalizeKey(alb.Composer, "")

			if tier <= 1 {
				if pl.AvoidSameArtistMinutes > 0 && artKey != "" {
					if lastArt := lastArtistPlay[artKey]; !lastArt.IsZero() && lastArt.After(artistCutoff) {
						continue
					}
				}
				if mostRecentArtist != "" && artKey == mostRecentArtist {
					continue
				}
			}
			if tier == 0 && pl.AvoidSameComposer && compKey != "" && pl.AvoidSameArtistMinutes > 0 {
				if lastComp := lastComposerPlay[compKey]; !lastComp.IsZero() && lastComp.After(artistCutoff) {
					continue
				}
			}

			if lastAlb.IsZero() {
				unseenPool = append(unseenPool, alb)
			} else {
				cooledPool = append(cooledPool, alb)
			}
		}

		// Deck-exhaustion preference: play unseen albums in the cycle before repeating cooled-down ones!
		if len(unseenPool) > 0 {
			return unseenPool[rng.Intn(len(unseenPool))]
		}
		if len(cooledPool) > 0 {
			return cooledPool[rng.Intn(len(cooledPool))]
		}
	}

	// Tier 3 (Zero-Dead-Air Fallback): pick among the least-recently-played album(s).
	return leastRecentlyPlayedAlbum(albums, lastAlbumPlay, rng)
}

func leastRecentlyPlayedAlbum(albums []AlbumFolder, lastAlbumPlay map[string]time.Time, rng *rand.Rand) AlbumFolder {
	var oldest time.Time
	var best []AlbumFolder
	for i, alb := range albums {
		t := lastAlbumPlay[alb.AlbumKey]
		if i == 0 || t.Before(oldest) {
			oldest = t
			best = []AlbumFolder{alb}
		} else if t.Equal(oldest) {
			best = append(best, alb)
		}
	}
	return best[rng.Intn(len(best))]
}

func pickTrackWithAntiRepeat(
	pl *Playlist,
	tracks []trackWithAlbum,
	history []PlayHistoryEntry,
	now time.Time,
	rng *rand.Rand,
) trackWithAlbum {
	if len(tracks) == 1 {
		return tracks[0]
	}

	trackCutoff := now.Add(-time.Duration(pl.AvoidSameTrackMinutes) * time.Minute)
	artistCutoff := now.Add(-time.Duration(pl.AvoidSameArtistMinutes) * time.Minute)

	lastTrackPlay := make(map[string]time.Time)
	lastArtistPlay := make(map[string]time.Time)
	lastComposerPlay := make(map[string]time.Time)

	for _, h := range history {
		if h.TrackPath != "" && h.AiredAt.After(lastTrackPlay[h.TrackPath]) {
			lastTrackPlay[h.TrackPath] = h.AiredAt
		}
		if h.ArtistKey != "" && h.AiredAt.After(lastArtistPlay[h.ArtistKey]) {
			lastArtistPlay[h.ArtistKey] = h.AiredAt
		}
		if h.ComposerKey != "" && h.AiredAt.After(lastComposerPlay[h.ComposerKey]) {
			lastComposerPlay[h.ComposerKey] = h.AiredAt
		}
	}

	for tier := 0; tier <= 2; tier++ {
		var unseenPool []trackWithAlbum
		var cooledPool []trackWithAlbum

		for _, item := range tracks {
			lastTrk := lastTrackPlay[item.trk.FilePath]
			if !lastTrk.IsZero() && pl.AvoidSameTrackMinutes > 0 && lastTrk.After(trackCutoff) {
				continue
			}

			artKey := normalizeKey(item.trk.Artist, item.alb.ArtistFolder)
			compKey := normalizeKey(item.trk.Composer, item.alb.Composer)

			if tier <= 1 && pl.AvoidSameArtistMinutes > 0 && artKey != "" {
				if lastArt := lastArtistPlay[artKey]; !lastArt.IsZero() && lastArt.After(artistCutoff) {
					continue
				}
			}
			if tier == 0 && pl.AvoidSameComposer && compKey != "" && pl.AvoidSameArtistMinutes > 0 {
				if lastComp := lastComposerPlay[compKey]; !lastComp.IsZero() && lastComp.After(artistCutoff) {
					continue
				}
			}

			if lastTrk.IsZero() {
				unseenPool = append(unseenPool, item)
			} else {
				cooledPool = append(cooledPool, item)
			}
		}

		if len(unseenPool) > 0 {
			return unseenPool[rng.Intn(len(unseenPool))]
		}
		if len(cooledPool) > 0 {
			return cooledPool[rng.Intn(len(cooledPool))]
		}
	}

	var oldest time.Time
	var best []trackWithAlbum
	for i, item := range tracks {
		t := lastTrackPlay[item.trk.FilePath]
		if i == 0 || t.Before(oldest) {
			oldest = t
			best = []trackWithAlbum{item}
		} else if t.Equal(oldest) {
			best = append(best, item)
		}
	}
	return best[rng.Intn(len(best))]
}
