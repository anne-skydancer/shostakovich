// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"maps"
	"slices"

	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
)

// Clone returns a deep copy of the station: every map and slice is freshly
// allocated, so callers may read or modify the result without holding the
// store lock and without racing writers that mutate the stored station.
//
// MediaAnalysisEntry and PlannedTrack values carry pointer fields; writers
// always replace those pointers rather than writing through them, so copying
// the entries by value is sufficient.
func (st Station) Clone() Station {
	out := st
	out.DJAccounts = slices.Clone(st.DJAccounts)
	out.LuaHooks = slices.Clone(st.LuaHooks)
	out.MediaAnalysis = maps.Clone(st.MediaAnalysis)
	out.Mounts = slices.Clone(st.Mounts)
	out.HLSVariants = slices.Clone(st.HLSVariants)
	out.PodcastEpisodes = slices.Clone(st.PodcastEpisodes)
	out.PlayHistory = slices.Clone(st.PlayHistory)
	if st.Playlists != nil {
		out.Playlists = make([]playlist.Playlist, len(st.Playlists))
		for i, pl := range st.Playlists {
			out.Playlists[i] = clonePlaylist(pl)
		}
	}
	return out
}

func clonePlaylist(pl playlist.Playlist) playlist.Playlist {
	pl.Scopes = slices.Clone(pl.Scopes)
	pl.TrackPaths = slices.Clone(pl.TrackPaths)
	pl.Schedules = slices.Clone(pl.Schedules)
	return pl
}

// Clone returns a deep copy of the user record.
func (u User) Clone() User {
	out := u
	out.SSHAuthorizedKeys = slices.Clone(u.SSHAuthorizedKeys)
	out.AllowedStationSlugs = slices.Clone(u.AllowedStationSlugs)
	return out
}
