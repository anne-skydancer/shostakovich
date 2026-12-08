// SPDX-License-Identifier: GPL-3.0-only

// Package podcast renders standards-compliant RSS 2.0 + iTunes audio podcast
// feeds for static stock-nginx serving (`/<station>/podcast.xml` and `/<station>/podcasts/*`).
package podcast

import (
	"bytes"
	"fmt"
	"html"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Config holds station-level podcast feed metadata.
type Config struct {
	IsEnabled   bool   `json:"is_enabled"`
	Title       string `json:"title"`
	Subtitle    string `json:"subtitle,omitempty"`
	Description string `json:"description"`
	Author      string `json:"author,omitempty"`
	Language    string `json:"language"`
	Category    string `json:"category"`
}

// Episode describes a single published audio file (uploaded episode or recorded live broadcast).
type Episode struct {
	GUID            string    `json:"guid"`
	Title           string    `json:"title"`
	Description     string    `json:"description,omitempty"`
	AudioFilename   string    `json:"audio_filename"`
	MIMEType        string    `json:"mime_type"`
	FileSizeBytes   int64     `json:"file_size_bytes"`
	DurationSeconds int       `json:"duration_seconds,omitempty"`
	PublishedAt     time.Time `json:"published_at"`
}

// DefaultConfig returns clean initial podcast metadata for a station.
func DefaultConfig(stationName string) Config {
	return Config{
		IsEnabled:   false,
		Title:       stationName + " Broadcast Archive",
		Description: "Recorded broadcasts and on-demand audio programs from " + stationName,
		Language:    "en",
		Category:    "Music",
	}
}

// RenderRSS produces a self-contained RSS 2.0 XML document with `<enclosure>` URLs
// pointing to portless stock-nginx static paths (`http(s)://<host>/<station>/podcasts/<file>`).
func RenderRSS(cfg Config, episodes []Episode, publicHost, stationSlug string, preferHTTPS bool) string {
	scheme := "http"
	if preferHTTPS {
		scheme = "https"
	}
	host := strings.TrimRight(strings.TrimSpace(publicHost), "/")
	if host == "" {
		host = "localhost"
	}
	feedURL := fmt.Sprintf("%s://%s/%s/podcast.xml", scheme, host, stationSlug)
	playerURL := fmt.Sprintf("%s://%s/public/%s", scheme, host, stationSlug)

	lang := strings.TrimSpace(cfg.Language)
	if lang == "" {
		lang = "en"
	}
	cat := strings.TrimSpace(cfg.Category)
	if cat == "" {
		cat = "Music"
	}

	sorted := make([]Episode, len(episodes))
	copy(sorted, episodes)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].PublishedAt.After(sorted[j].PublishedAt)
	})

	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:atom="http://www.w3.org/2005/Atom">` + "\n")
	b.WriteString("  <channel>\n")
	fmt.Fprintf(&b, "    <title>%s</title>\n", html.EscapeString(cfg.Title))
	fmt.Fprintf(&b, "    <link>%s</link>\n", html.EscapeString(playerURL))
	fmt.Fprintf(&b, "    <atom:link href=%q rel=\"self\" type=\"application/rss+xml\" />\n", feedURL)
	fmt.Fprintf(&b, "    <description>%s</description>\n", html.EscapeString(cfg.Description))
	fmt.Fprintf(&b, "    <language>%s</language>\n", html.EscapeString(lang))
	if cfg.Author != "" {
		fmt.Fprintf(&b, "    <itunes:author>%s</itunes:author>\n", html.EscapeString(cfg.Author))
	}
	if cfg.Subtitle != "" {
		fmt.Fprintf(&b, "    <itunes:subtitle>%s</itunes:subtitle>\n", html.EscapeString(cfg.Subtitle))
	}
	fmt.Fprintf(&b, "    <itunes:category text=%q />\n", cat)

	for _, ep := range sorted {
		escapedFile := url.PathEscape(ep.AudioFilename)
		audioURL := fmt.Sprintf("%s://%s/%s/podcasts/%s", scheme, host, stationSlug, escapedFile)
		mime := ep.MIMEType
		if mime == "" {
			mime = "audio/mpeg"
		}
		pubDate := ep.PublishedAt.UTC().Format(time.RFC1123Z)

		b.WriteString("    <item>\n")
		fmt.Fprintf(&b, "      <title>%s</title>\n", html.EscapeString(ep.Title))
		fmt.Fprintf(&b, "      <guid isPermaLink=\"false\">%s</guid>\n", html.EscapeString(ep.GUID))
		fmt.Fprintf(&b, "      <pubDate>%s</pubDate>\n", html.EscapeString(pubDate))
		if ep.Description != "" {
			fmt.Fprintf(&b, "      <description>%s</description>\n", html.EscapeString(ep.Description))
		}
		fmt.Fprintf(&b, "      <enclosure url=%q length=\"%d\" type=%q />\n", audioURL, ep.FileSizeBytes, mime)
		if ep.DurationSeconds > 0 {
			fmt.Fprintf(&b, "      <itunes:duration>%d</itunes:duration>\n", ep.DurationSeconds)
		}
		b.WriteString("    </item>\n")
	}

	b.WriteString("  </channel>\n")
	b.WriteString("</rss>\n")
	return b.String()
}
