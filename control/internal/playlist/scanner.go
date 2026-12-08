// SPDX-License-Identifier: GPL-3.0-only

// Package playlist implements Shostakovich's storage-native hierarchy scanner
// (Storage -> Artist -> Album Folder -> Ordered Tracks), Broadcast-Unit playlist
// selector (Track Shuffle, Album Shuffle, Track Sequential, Album Sequential),
// strict priority tiers with equal-tier weighting, per-playlist anti-repeat with
// zero-dead-air relaxation, and station-timezone-aware schedule recurrence.
package playlist

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// StorageRoot identifies a named media storage root scanned for a station.
type StorageRoot struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// TrackEntry represents one scanned audio track inside an AlbumFolder.
type TrackEntry struct {
	MediaID          uint64   `json:"media_id"`
	StorageName      string   `json:"storage_name"`
	RelativePath     string   `json:"relative_path"`
	FilePath         string   `json:"file_path"`
	ArtistFolder     string   `json:"artist_folder"`
	AlbumFolder      string   `json:"album_folder"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Composer         string   `json:"composer"`
	Album            string   `json:"album"`
	DiscNumber       int      `json:"disc_number"`
	TrackNumber      int      `json:"track_number"`
	TrackLUFS        *float32 `json:"track_lufs,omitempty"`
	AlbumLUFS        *float32 `json:"album_lufs,omitempty"`
	IsEncrypted      bool     `json:"is_encrypted"`
	IsClipped        bool     `json:"is_clipped"`
	ClippedPlayCount uint16   `json:"clipped_play_count"`
	CueInFrames48k   *uint64  `json:"cue_in_frames_48k,omitempty"`
	CueOutFrames48k  *uint64  `json:"cue_out_frames_48k,omitempty"`
	CrossfadeMs      *uint32  `json:"crossfade_ms,omitempty"`
}

// AlbumFolder represents an atomic whole-disc / multi-disc work folder under
// Storage -> Artist -> Album Folder -> Ordered Tracks.
type AlbumFolder struct {
	AlbumKey     string       `json:"album_key"` // "<storage>:<relative_dir>"
	StorageName  string       `json:"storage_name"`
	RelativeDir  string       `json:"relative_dir"`
	ArtistFolder string       `json:"artist_folder"`
	AlbumFolder  string       `json:"album_folder"`
	Artist       string       `json:"artist"`
	Composer     string       `json:"composer"`
	AlbumTitle   string       `json:"album_title"`
	AlbumLUFS    *float32     `json:"album_lufs,omitempty"`
	Tracks       []TrackEntry `json:"tracks"`
}

// LibraryCatalog holds the scanned Storage -> Artist -> Album Folder -> Tracks tree.
type LibraryCatalog struct {
	Albums []AlbumFolder `json:"albums"`
}

var allowedAudioExtensions = map[string]bool{
	".flac": true,
	".wav":  true,
	".aiff": true,
	".aif":  true,
	".mp3":  true,
	".ogg":  true,
	".opus": true,
	".m4a":  true,
	".aac":  true,
	".m4p":  true, // Scanned so FairPlay DRM files are flagged IsEncrypted rather than silently mystery-dropped
}

// Explicit disc + track filename pattern handling flexible real-world separators:
//   - "1-01 Prelude"
//   - "1 - 01 Prelude"
//   - "01 - 01 - Prelude"
//   - "1 – 01 – Prelude" / "1 — 01 — Prelude" (Unicode en-dash / em-dash)
//   - "1.01 Prelude" / "1_01_Prelude"
//   - "CD1 - 01 Prelude" / "CD 2 - 04 Act III" / "Disc 1 - 02 Celeste Aida"
var explicitDiscTrackRe = regexp.MustCompile(
	`(?i)^\s*(?:(?:cd|disc|disk)\s*)?(\d{1,2})\s*(?:[-._]|–|—)\s*(\d{1,3})(?:\s*(?:[-._)]|–|—)\s*|\s+)(.*)$`,
)

// Bare explicit disc+track with no trailing title (e.g. "1 - 01" or "2-04").
var bareDiscTrackRe = regexp.MustCompile(
	`(?i)^\s*(?:(?:cd|disc|disk)\s*)?(\d{1,2})\s*(?:[-._]|–|—)\s*(\d{1,3})\s*$`,
)

// Single leading track number (e.g. "01 - Innuendo", "02. I'm Going Slightly Mad", "03 Headlong").
var singleTrackRe = regexp.MustCompile(
	`^\s*(\d{1,3})(?:\s*(?:[-._)]|–|—)\s*|\s+)(.+)$`,
)

var bareSingleTrackRe = regexp.MustCompile(`^\s*(\d{1,3})\s*$`)

// ParsedFilenameOrder holds disc/track numbers and clean title parsed from a track's filename stem.
type ParsedFilenameOrder struct {
	HasExplicitDisc bool
	DiscNumber      int
	HasTrack        bool
	TrackNumber     int
	CleanTitle      string
}

// ParseDiscAndTrackFromFilename normalizes flexible multi-disc and single-disc track prefixes.
func ParseDiscAndTrackFromFilename(filename string) ParsedFilenameOrder {
	stem := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	trimmed := strings.TrimSpace(stem)

	if m := explicitDiscTrackRe.FindStringSubmatch(trimmed); m != nil {
		disc, _ := strconv.Atoi(m[1])
		trk, _ := strconv.Atoi(m[2])
		title := strings.TrimSpace(m[3])
		if title == "" {
			title = trimmed
		}
		if disc < 1 {
			disc = 1
		}
		return ParsedFilenameOrder{
			HasExplicitDisc: true,
			DiscNumber:      disc,
			HasTrack:        true,
			TrackNumber:     trk,
			CleanTitle:      title,
		}
	}

	if m := bareDiscTrackRe.FindStringSubmatch(trimmed); m != nil {
		disc, _ := strconv.Atoi(m[1])
		trk, _ := strconv.Atoi(m[2])
		if disc < 1 {
			disc = 1
		}
		return ParsedFilenameOrder{
			HasExplicitDisc: true,
			DiscNumber:      disc,
			HasTrack:        true,
			TrackNumber:     trk,
			CleanTitle:      trimmed,
		}
	}

	if m := singleTrackRe.FindStringSubmatch(trimmed); m != nil {
		trk, _ := strconv.Atoi(m[1])
		title := strings.TrimSpace(m[2])
		if title == "" {
			title = trimmed
		}
		return ParsedFilenameOrder{
			HasExplicitDisc: false,
			DiscNumber:      1,
			HasTrack:        true,
			TrackNumber:     trk,
			CleanTitle:      title,
		}
	}

	if m := bareSingleTrackRe.FindStringSubmatch(trimmed); m != nil {
		trk, _ := strconv.Atoi(m[1])
		return ParsedFilenameOrder{
			HasExplicitDisc: false,
			DiscNumber:      1,
			HasTrack:        true,
			TrackNumber:     trk,
			CleanTitle:      trimmed,
		}
	}

	return ParsedFilenameOrder{
		HasExplicitDisc: false,
		DiscNumber:      1,
		HasTrack:        false,
		TrackNumber:     0,
		CleanTitle:      trimmed,
	}
}

// embeddedTags holds lightweight metadata extracted in pure Go from FLAC/ID3v2/MP4 headers.
type embeddedTags struct {
	Title       string
	Artist      string
	Composer    string
	Album       string
	DiscNumber  int
	TrackNumber int
	IsEncrypted bool
}

// ReconcileDiscAndTrack combines embedded tags with filename prefixes so multi-disc
// single-folder works (like "1 - 01" and "2 - 01" with missing DISCNUMBER tags)
// never interleave Disc 1 and Disc 2.
func ReconcileDiscAndTrack(tagDisc, tagTrack int, fn ParsedFilenameOrder) (effectiveDisc, effectiveTrack int) {
	switch {
	case fn.HasExplicitDisc && (tagDisc <= 0 || (tagDisc == 1 && fn.DiscNumber > 1)):
		// Filename explicitly indicates Disc N (e.g. "2 - 01") while tag omitted DISCNUMBER or left default 1.
		effectiveDisc = fn.DiscNumber
	case tagDisc > 0:
		effectiveDisc = tagDisc
	default:
		effectiveDisc = fn.DiscNumber
	}
	if effectiveDisc < 1 {
		effectiveDisc = 1
	}

	switch {
	case tagTrack > 0 && (!fn.HasExplicitDisc || tagDisc == fn.DiscNumber || !fn.HasTrack):
		effectiveTrack = tagTrack
	case fn.HasTrack:
		effectiveTrack = fn.TrackNumber
	default:
		effectiveTrack = tagTrack
	}
	return effectiveDisc, effectiveTrack
}

// ScanLibraryHierarchy walks Storage -> Artist -> Album Folder -> Tracks across one or more roots.
func ScanLibraryHierarchy(roots []StorageRoot) LibraryCatalog {
	albumMap := make(map[string]*AlbumFolder)
	var albumKeys []string
	var nextMediaID uint64 = 1

	for _, root := range roots {
		storageName := strings.TrimSpace(root.Name)
		if storageName == "" {
			storageName = "default"
		}
		cleanRoot := filepath.Clean(root.Path)
		info, err := os.Stat(cleanRoot)
		if err != nil || !info.IsDir() {
			continue
		}

		_ = filepath.WalkDir(cleanRoot, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if !allowedAudioExtensions[ext] {
				return nil
			}

			relPath, err := filepath.Rel(cleanRoot, path)
			if err != nil {
				return nil
			}
			relSlash := filepath.ToSlash(relPath)
			parts := strings.Split(relSlash, "/")

			var artistFolder, albumFolder, relDir string
			switch len(parts) {
			case 1:
				artistFolder = ""
				albumFolder = "(Root)"
				relDir = "."
			case 2:
				artistFolder = parts[0]
				albumFolder = parts[0]
				relDir = parts[0]
			default:
				artistFolder = parts[0]
				albumFolder = strings.Join(parts[1:len(parts)-1], "/")
				relDir = strings.Join(parts[:len(parts)-1], "/")
			}

			fnOrder := ParseDiscAndTrackFromFilename(d.Name())
			tags := inspectAudioHeader(path, ext)
			effDisc, effTrack := ReconcileDiscAndTrack(tags.DiscNumber, tags.TrackNumber, fnOrder)

			title := strings.TrimSpace(tags.Title)
			if title == "" {
				title = fnOrder.CleanTitle
			}
			artist := strings.TrimSpace(tags.Artist)
			if artist == "" {
				artist = artistFolder
			}
			albumTitle := strings.TrimSpace(tags.Album)
			if albumTitle == "" {
				if albumFolder != "(Root)" {
					albumTitle = filepath.Base(albumFolder)
				}
			}

			albumKey := storageName + ":" + relDir
			alb, exists := albumMap[albumKey]
			if !exists {
				alb = &AlbumFolder{
					AlbumKey:     albumKey,
					StorageName:  storageName,
					RelativeDir:  relDir,
					ArtistFolder: artistFolder,
					AlbumFolder:  albumFolder,
					Artist:       artist,
					Composer:     strings.TrimSpace(tags.Composer),
					AlbumTitle:   albumTitle,
				}
				albumMap[albumKey] = alb
				albumKeys = append(albumKeys, albumKey)
			} else {
				if alb.Artist == "" && artist != "" {
					alb.Artist = artist
				}
				if alb.Composer == "" && tags.Composer != "" {
					alb.Composer = strings.TrimSpace(tags.Composer)
				}
				if alb.AlbumTitle == "" && albumTitle != "" {
					alb.AlbumTitle = albumTitle
				}
			}

			alb.Tracks = append(alb.Tracks, TrackEntry{
				MediaID:      nextMediaID,
				StorageName:  storageName,
				RelativePath: relSlash,
				FilePath:     path,
				ArtistFolder: artistFolder,
				AlbumFolder:  albumFolder,
				Title:        title,
				Artist:       artist,
				Composer:     strings.TrimSpace(tags.Composer),
				Album:        albumTitle,
				DiscNumber:   effDisc,
				TrackNumber:  effTrack,
				IsEncrypted:  tags.IsEncrypted,
			})
			nextMediaID++
			return nil
		})
	}

	sort.Strings(albumKeys)
	albums := make([]AlbumFolder, 0, len(albumKeys))
	for _, k := range albumKeys {
		alb := albumMap[k]
		SortAlbumTracks(alb.Tracks)
		// Re-number deterministic sequential MediaIDs after sorting so snapshots remain stable across scans.
		albums = append(albums, *alb)
	}
	var stableID uint64 = 1
	for i := range albums {
		for j := range albums[i].Tracks {
			albums[i].Tracks[j].MediaID = stableID
			stableID++
		}
	}
	return LibraryCatalog{Albums: albums}
}

// SortAlbumTracks orders tracks inside an album folder by (DiscNumber, TrackNumber, case-folded RelativePath).
func SortAlbumTracks(tracks []TrackEntry) {
	sort.Slice(tracks, func(i, j int) bool {
		if tracks[i].DiscNumber != tracks[j].DiscNumber {
			return tracks[i].DiscNumber < tracks[j].DiscNumber
		}
		if tracks[i].TrackNumber != tracks[j].TrackNumber {
			// Tracks with a parsed/tagged positive number precede unnumbered bonus files (0).
			ti, tj := tracks[i].TrackNumber, tracks[j].TrackNumber
			if ti == 0 {
				return false
			}
			if tj == 0 {
				return true
			}
			return ti < tj
		}
		li := strings.ToLower(tracks[i].RelativePath)
		lj := strings.ToLower(tracks[j].RelativePath)
		if li != lj {
			return li < lj
		}
		return tracks[i].RelativePath < tracks[j].RelativePath
	})
}

// inspectAudioHeader performs bounded, pure-Go header inspection (max 128 KiB) for
// FairPlay/ISO-BMFF DRM markers, FLAC Vorbis comments, and MP3 ID3v2.3/v2.4 frames.
func inspectAudioHeader(path string, ext string) embeddedTags {
	var out embeddedTags
	if ext == ".m4p" {
		out.IsEncrypted = true
	}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()

	buf := make([]byte, 128*1024)
	n, _ := io.ReadFull(f, buf)
	if n < 8 {
		return out
	}
	header := buf[:n]

	// ISO BMFF / MP4 / M4A FairPlay DRM marker check
	if len(header) >= 12 && string(header[4:8]) == "ftyp" {
		if string(header[8:12]) == "M4P " ||
			bytes.Contains(header, []byte("drms")) ||
			bytes.Contains(header, []byte("sinf")) ||
			bytes.Contains(header, []byte("schi")) {
			out.IsEncrypted = true
		}
		return out
	}

	// Native FLAC Vorbis Comment block (block type 4)
	if len(header) >= 8 && string(header[:4]) == "fLaC" {
		parseFLACComments(header[4:], &out)
		return out
	}

	// ID3v2.3 / ID3v2.4 tag header ("ID3")
	if len(header) >= 10 && string(header[:3]) == "ID3" {
		parseID3v2(header, &out)
		return out
	}

	return out
}

func parseLeadingInt(val string) int {
	val = strings.TrimSpace(val)
	if idx := strings.IndexByte(val, '/'); idx >= 0 {
		val = strings.TrimSpace(val[:idx])
	}
	n, err := strconv.Atoi(val)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func parseFLACComments(data []byte, out *embeddedTags) {
	pos := 0
	for pos+4 <= len(data) {
		isLast := (data[pos] & 0x80) != 0
		blockType := data[pos] & 0x7F
		blockLen := int(data[pos+1])<<16 | int(data[pos+2])<<8 | int(data[pos+3])
		pos += 4
		if blockLen < 0 || pos+blockLen > len(data) {
			return
		}
		if blockType == 4 {
			block := data[pos : pos+blockLen]
			if len(block) < 8 {
				return
			}
			vendorLen := int(binary.LittleEndian.Uint32(block[:4]))
			cpos := 4 + vendorLen
			if vendorLen < 0 || cpos+4 > len(block) {
				return
			}
			count := int(binary.LittleEndian.Uint32(block[cpos : cpos+4]))
			cpos += 4
			for i := 0; i < count && i < 256 && cpos+4 <= len(block); i++ {
				clen := int(binary.LittleEndian.Uint32(block[cpos : cpos+4]))
				cpos += 4
				if clen < 0 || cpos+clen > len(block) {
					break
				}
				kv := string(block[cpos : cpos+clen])
				cpos += clen
				if eq := strings.IndexByte(kv, '='); eq > 0 {
					applyTagKV(strings.ToUpper(strings.TrimSpace(kv[:eq])), strings.TrimSpace(kv[eq+1:]), out)
				}
			}
			return
		}
		pos += blockLen
		if isLast {
			return
		}
	}
}

func parseID3v2(data []byte, out *embeddedTags) {
	if len(data) < 10 {
		return
	}
	version := data[3]
	if version != 3 && version != 4 {
		return
	}
	tagSize := decodeSynchsafe32(data[6:10])
	end := 10 + tagSize
	if end > len(data) {
		end = len(data)
	}
	pos := 10
	for pos+10 <= end {
		frameID := string(data[pos : pos+4])
		if frameID[0] == 0 {
			break
		}
		var frameSize int
		if version == 4 {
			frameSize = decodeSynchsafe32(data[pos+4 : pos+8])
		} else {
			frameSize = int(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		}
		pos += 10
		if frameSize <= 1 || pos+frameSize > end {
			break
		}
		payload := data[pos : pos+frameSize]
		pos += frameSize

		text := decodeID3Text(payload)
		switch frameID {
		case "TIT2":
			applyTagKV("TITLE", text, out)
		case "TPE1":
			applyTagKV("ARTIST", text, out)
		case "TALB":
			applyTagKV("ALBUM", text, out)
		case "TCOM":
			applyTagKV("COMPOSER", text, out)
		case "TPOS":
			applyTagKV("DISCNUMBER", text, out)
		case "TRCK":
			applyTagKV("TRACKNUMBER", text, out)
		}
	}
}

func decodeSynchsafe32(b []byte) int {
	return (int(b[0]&0x7F) << 21) | (int(b[1]&0x7F) << 14) | (int(b[2]&0x7F) << 7) | int(b[3]&0x7F)
}

func decodeID3Text(payload []byte) string {
	if len(payload) < 2 {
		return ""
	}
	enc := payload[0]
	body := payload[1:]
	var s string
	switch enc {
	case 0: // ISO-8859-1
		runes := make([]rune, 0, len(body))
		for _, b := range body {
			if b == 0 {
				break
			}
			runes = append(runes, rune(b))
		}
		s = string(runes)
	case 1, 2: // UTF-16 with BOM or UTF-16BE
		bigEndian := enc == 2
		if enc == 1 && len(body) >= 2 {
			if body[0] == 0xFE && body[1] == 0xFF {
				bigEndian = true
				body = body[2:]
			} else if body[0] == 0xFF && body[1] == 0xFE {
				bigEndian = false
				body = body[2:]
			}
		}
		u16 := make([]uint16, 0, len(body)/2)
		for i := 0; i+1 < len(body); i += 2 {
			var v uint16
			if bigEndian {
				v = binary.BigEndian.Uint16(body[i : i+2])
			} else {
				v = binary.LittleEndian.Uint16(body[i : i+2])
			}
			if v == 0 {
				break
			}
			u16 = append(u16, v)
		}
		s = string(utf16.Decode(u16))
	case 3: // UTF-8
		if nul := bytes.IndexByte(body, 0); nul >= 0 {
			body = body[:nul]
		}
		if utf8.Valid(body) {
			s = string(body)
		}
	}
	return strings.TrimSpace(s)
}

func applyTagKV(key, val string, out *embeddedTags) {
	if val == "" {
		return
	}
	switch key {
	case "TITLE":
		if out.Title == "" {
			out.Title = val
		}
	case "ARTIST":
		if out.Artist == "" {
			out.Artist = val
		}
	case "ALBUM":
		if out.Album == "" {
			out.Album = val
		}
	case "COMPOSER":
		if out.Composer == "" {
			out.Composer = val
		}
	case "DISCNUMBER", "DISC":
		if n := parseLeadingInt(val); n > 0 {
			out.DiscNumber = n
		}
	case "TRACKNUMBER", "TRACK":
		if n := parseLeadingInt(val); n > 0 {
			out.TrackNumber = n
		}
	}
}
