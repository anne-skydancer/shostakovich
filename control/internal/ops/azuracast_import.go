// SPDX-License-Identifier: GPL-3.0-only

package ops

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
)

// MigrationPlan summarizes a clean-room dry-run translation of an exported station
// JSON document into Shostakovich's native Broadcast-Unit playlist & open-DSP model.
type MigrationPlan struct {
	StationName            string              `json:"station_name"`
	SuggestedSlug          string              `json:"suggested_slug"`
	SuggestedDSPPreset     string              `json:"suggested_dsp_preset"`
	EnableHLS              bool                `json:"enable_hls"`
	MappedPlaylists        []playlist.Playlist `json:"mapped_playlists"`
	DetectedLiquidsoapSlts []string            `json:"detected_liquidsoap_slots"`
	Warnings               []string            `json:"warnings"`
	CookbookMarkdown       string              `json:"cookbook_markdown"`
}

// DryRunImportStationJSON inventories a clean JSON station export (name, genre,
// playlists, custom Liquidsoap slot strings, and audio processor hints) without
// mutating live state, producing mapped Shostakovich Broadcast-Unit playlists and
// actionable migration notes.
func DryRunImportStationJSON(rawJSON []byte) (*MigrationPlan, error) {
	var src struct {
		Name       string         `json:"name"`
		ShortName  string         `json:"short_name"`
		Genre      string         `json:"genre"`
		EnableHLS  bool           `json:"enable_hls"`
		BackendCfg map[string]any `json:"backend_config"`
		Playlists  []struct {
			Name      string   `json:"name"`
			Order     string   `json:"order"`
			Weight    int      `json:"weight"`
			IsEnabled bool     `json:"is_enabled"`
			IsJingle  bool     `json:"is_jingle"`
			Folders   []string `json:"folders"`
		} `json:"playlists"`
	}
	if err := json.Unmarshal(rawJSON, &src); err != nil {
		return nil, fmt.Errorf("ops: parse import JSON: %w", err)
	}

	slug := sanitizeSlug(src.ShortName)
	if slug == "" {
		slug = sanitizeSlug(src.Name)
	}
	if slug == "" {
		slug = "imported-station"
	}

	preset := "general_radio"
	if strings.Contains(strings.ToLower(src.Genre), "classic") || strings.Contains(strings.ToLower(src.Genre), "opera") {
		preset = "classical"
	}

	plan := &MigrationPlan{
		StationName:        strings.TrimSpace(src.Name),
		SuggestedSlug:      slug,
		SuggestedDSPPreset: preset,
		EnableHLS:          src.EnableHLS,
		CookbookMarkdown:   LiquidsoapToLuaCookbook(),
	}

	// Flag proprietary components that Shostakovich intentionally replaces with open GPL-3.0 equivalents
	if rawStereoTool, ok := src.BackendCfg["stereo_tool_license_key"]; ok && fmt.Sprint(rawStereoTool) != "" {
		plan.Warnings = append(plan.Warnings,
			"Proprietary Stereo Tool configuration detected: Shostakovich replaces Stereo Tool with built-in open GPL-3.0 broadcast DSP (`general_radio` / `classical` presets).")
	}

	slotMap := map[string]string{
		"custom_config_top":           "top",
		"custom_config_pre_playlists": "pre_playlists",
		"custom_config_pre_live":      "pre_live",
		"custom_config_pre_crossfade": "pre_crossfade",
		"custom_config":               "main",
		"custom_config_bottom":        "bottom",
	}
	for k, shostSlot := range slotMap {
		if v, ok := src.BackendCfg[k]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" {
			plan.DetectedLiquidsoapSlts = append(plan.DetectedLiquidsoapSlts, shostSlot)
			plan.Warnings = append(plan.Warnings,
				fmt.Sprintf("Custom Liquidsoap block in slot [%s] requires review and translation to Lua 5.4 (see attached Cookbook).", shostSlot))
		}
	}

	for idx, p := range src.Playlists {
		mode := playlist.ModeTrackShuffle
		switch strings.ToLower(strings.TrimSpace(p.Order)) {
		case "sequential":
			if preset == "classical" {
				mode = playlist.ModeAlbumSequential
			} else {
				mode = playlist.ModeTrackSequential
			}
		default:
			if preset == "classical" && !p.IsJingle {
				mode = playlist.ModeAlbumShuffle
			}
		}

		var scopes []playlist.PlaylistScope
		for _, folder := range p.Folders {
			clean := strings.Trim(strings.ReplaceAll(folder, "\\", "/"), "/")
			if clean == "" {
				continue
			}
			parts := strings.SplitN(clean, "/", 2)
			sc := playlist.PlaylistScope{ArtistFolder: parts[0]}
			if len(parts) == 2 {
				sc.AlbumFolder = parts[1]
			}
			scopes = append(scopes, sc)
		}

		w := p.Weight
		if w <= 0 {
			w = 10
		}
		var pause uint32
		if mode == playlist.ModeAlbumShuffle || mode == playlist.ModeAlbumSequential {
			pause = 2500
		}

		plan.MappedPlaylists = append(plan.MappedPlaylists, playlist.Playlist{
			ID:                     int64(idx + 1),
			Name:                   p.Name,
			IsEnabled:              p.IsEnabled,
			PlayMode:               mode,
			Priority:               10,
			Weight:                 w,
			IsJingle:               p.IsJingle,
			InterAlbumPauseMs:      pause,
			AvoidSameTrackMinutes:  180,
			AvoidSameAlbumMinutes:  720,
			AvoidSameArtistMinutes: 60,
			Scopes:                 scopes,
		})
	}

	return plan, nil
}

// LiquidsoapToLuaCookbook returns the built-in clean-room reference guide mapping
// common Liquidsoap idioms into Shostakovich's sandboxed Lua 5.4 hook slots.
func LiquidsoapToLuaCookbook() string {
	return `# Liquidsoap -> Shostakovich Lua 5.4 Migration Cookbook

1. **Metadata Rewriting (slot: ` + "`main`" + `)**:
` + "```lua" + `
shostakovich.on_metadata(function(track)
    return {
        title  = track.title,
        artist = track.artist,
        album  = track.album
    }
end)
` + "```" + `
2. **Live DJ Authorization / Logging (slot: ` + "`pre_live`" + `)**:
` + "```lua" + `
shostakovich.on_dj_connect(function(dj_username)
    shostakovich.log("Live DJ connected: " .. dj_username)
    return true
end)
` + "```" + `
3. **Whole-Album & Multi-Movement Classical Works**:
   No custom scripting needed! Set playlist mode to ` + "`album_shuffle`" + ` and station DSP preset to ` + "`classical`" + `.
`
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	return strings.Trim(b.String(), "-")
}
