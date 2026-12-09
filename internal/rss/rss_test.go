package rss

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"podget/internal/show"
)

type parsedFeed struct {
	Channel struct {
		Title string `xml:"title"`
		Items []struct {
			Title     string `xml:"title"`
			GUID      string `xml:"guid"`
			PubDate   string `xml:"pubDate"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
				Type   string `xml:"type,attr"`
			} `xml:"enclosure"`
		} `xml:"item"`
	} `xml:"channel"`
}

func TestWriteFeed(t *testing.T) {
	s := show.Show{
		Title: "A & B",
		Episodes: []show.Episode{{
			ID:        "abc",
			Title:     "First <one>",
			Published: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
			File:      "Show/2026-12-08 - First.m4a",
			Number:    7,
			Size:      1234,
		}},
	}
	var out bytes.Buffer

	if err := Write(&out, "ab", s, "https://pod.example.ts.net/ab"); err != nil {
		t.Fatal(err)
	}

	var feed parsedFeed
	if err := xml.Unmarshal(out.Bytes(), &feed); err != nil {
		t.Fatalf("feed is not valid XML: %v\n%s", err, out.String())
	}
	if feed.Channel.Title != "A & B" || len(feed.Channel.Items) != 1 {
		t.Fatalf("channel = %+v", feed.Channel)
	}
	item := feed.Channel.Items[0]
	if item.Title != "First <one>" || item.GUID != "youtube:abc" {
		t.Errorf("item title %q guid %q", item.Title, item.GUID)
	}
	if item.PubDate != "Tue, 08 Dec 2026 12:00:00 +0000" {
		t.Errorf("pubDate = %q", item.PubDate)
	}
	if item.Enclosure.URL != "https://pod.example.ts.net/ab/abc.m4a" || item.Enclosure.Length != 1234 || item.Enclosure.Type != "audio/mp4" {
		t.Errorf("enclosure = %+v", item.Enclosure)
	}
	if !strings.Contains(out.String(), "<itunes:episode>7</itunes:episode>") {
		t.Error("missing itunes:episode")
	}
	if !strings.Contains(out.String(), `xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"`) {
		t.Error("missing itunes namespace")
	}
}

func TestWriteFeedUsesSlugWithoutChannelInfo(t *testing.T) {
	var out bytes.Buffer

	if err := Write(&out, "ab", show.Show{}, "https://pod.example.ts.net/ab"); err != nil {
		t.Fatal(err)
	}

	var feed parsedFeed
	if err := xml.Unmarshal(out.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	if feed.Channel.Title != "ab" {
		t.Errorf("title = %q, want ab", feed.Channel.Title)
	}
}
