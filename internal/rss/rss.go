package rss

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"time"

	"podget/internal/show"
)

type rss struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	Itunes  string     `xml:"xmlns:itunes,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string      `xml:"title"`
	Link        string      `xml:"link"`
	Description string      `xml:"description"`
	Author      string      `xml:"itunes:author,omitempty"`
	Image       *itunesHref `xml:"itunes:image,omitempty"`
	Explicit    string      `xml:"itunes:explicit"`
	Block       string      `xml:"itunes:block"`
	Items       []rssItem   `xml:"item"`
}

type itunesHref struct {
	Href string `xml:"href,attr"`
}

type rssItem struct {
	Title       string       `xml:"title"`
	Link        string       `xml:"link,omitempty"`
	Description string       `xml:"description"`
	GUID        rssGUID      `xml:"guid"`
	PubDate     string       `xml:"pubDate"`
	Enclosure   rssEnclosure `xml:"enclosure"`
	Duration    int          `xml:"itunes:duration,omitempty"`
	Episode     int          `xml:"itunes:episode,omitempty"`
	Image       *itunesHref  `xml:"itunes:image,omitempty"`
}

type rssGUID struct {
	IsPermaLink string `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type rssEnclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

// base_url is where this feed's folder is served, e.g. https://pod.example.ts.net/foo
func Write(w io.Writer, slug string, s show.Show, base_url string) error {
	title := s.Title
	if title == "" {
		title = slug
	}
	link := s.Link
	if link == "" {
		link = base_url + "/"
	}
	channel := rssChannel{
		Title:       title,
		Link:        link,
		Description: s.Description,
		Author:      s.Title,
		Image:       optionalHref(s.Image),
		Explicit:    "false",
		Block:       "Yes",
	}
	for _, e := range s.Episodes {
		channel.Items = append(channel.Items, rssItem{
			Title:       e.Title,
			Link:        e.Link,
			Description: e.Description,
			GUID:        rssGUID{IsPermaLink: "false", Value: "youtube:" + e.ID},
			PubDate:     e.Published.UTC().Format(time.RFC1123Z),
			Enclosure: rssEnclosure{
				URL:    base_url + "/" + url.PathEscape(e.ID) + ".m4a",
				Length: e.Size,
				Type:   "audio/mp4",
			},
			Duration: e.Duration,
			Episode:  e.Number,
			Image:    optionalHref(e.Image),
		})
	}

	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	encoder := xml.NewEncoder(w)
	encoder.Indent("", "\t")
	doc := rss{
		Version: "2.0",
		Itunes:  "http://www.itunes.com/dtds/podcast-1.0.dtd",
		Channel: channel,
	}
	if err := encoder.Encode(doc); err != nil {
		return fmt.Errorf("encode feed: %w", err)
	}
	return encoder.Close()
}

func optionalHref(href string) *itunesHref {
	if href == "" {
		return nil
	}
	return &itunesHref{Href: href}
}
