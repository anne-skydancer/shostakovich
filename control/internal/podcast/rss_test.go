// SPDX-License-Identifier: GPL-3.0-only

package podcast

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"
)

func TestRenderRSSProducesValidXMLWithPortlessNginxEnclosures(t *testing.T) {
	cfg := Config{
		IsEnabled:   true,
		Title:       "Symphony Hall Concerts",
		Description: "Live classical broadcasts",
		Author:      "Anne",
		Language:    "en",
		Category:    "Music",
	}
	eps := []Episode{
		{
			GUID:            "ep-1",
			Title:           "Shostakovich Symphony No. 7 Live",
			Description:     "Recorded evening concert",
			AudioFilename:   "live-1796700000-anne.mp3",
			MIMEType:        "audio/mpeg",
			FileSizeBytes:   52428800,
			DurationSeconds: 4680,
			PublishedAt:     time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
		},
	}

	rss := RenderRSS(cfg, eps, "radio.skydancer.net", "classical", false)
	if !strings.Contains(rss, `http://radio.skydancer.net/classical/podcasts/live-1796700000-anne.mp3`) {
		t.Fatalf("expected portless podcast enclosure URL in RSS:\n%s", rss)
	}

	var parsed struct {
		XMLName xml.Name `xml:"rss"`
		Channel struct {
			Title string `xml:"title"`
			Items []struct {
				Title string `xml:"title"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal([]byte(rss), &parsed); err != nil {
		t.Fatalf("generated RSS failed strict XML unmarshal: %v", err)
	}
	if parsed.Channel.Title != "Symphony Hall Concerts" || len(parsed.Channel.Items) != 1 {
		t.Fatalf("unexpected parsed RSS structure: %+v", parsed)
	}
}
