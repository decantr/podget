package sponsorblock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"podget/internal/cut"
)

const default_url = "https://sponsor.ajay.app"

var categories = []string{"sponsor", "selfpromo", "interaction"}

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func New() Client {
	return Client{BaseURL: default_url, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

type videoSegments struct {
	VideoID  string `json:"videoID"`
	Segments []struct {
		Category   string     `json:"category"`
		ActionType string     `json:"actionType"`
		Segment    [2]float64 `json:"segment"`
	} `json:"segments"`
}

// Asks by a 4-character hash prefix, so SponsorBlock never learns which video was looked up
func (c Client) Segments(ctx context.Context, video_id string) ([]cut.Segment, error) {
	hash := sha256.Sum256([]byte(video_id))
	query, err := json.Marshal(categories)
	if err != nil {
		return nil, err
	}
	address := c.BaseURL + "/api/skipSegments/" + hex.EncodeToString(hash[:])[:4] + "?categories=" + url.QueryEscape(string(query))
	request, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sponsorblock: %s", response.Status)
	}
	var videos []videoSegments
	if err := json.NewDecoder(response.Body).Decode(&videos); err != nil {
		return nil, fmt.Errorf("sponsorblock: %w", err)
	}
	var segments []cut.Segment
	for _, video := range videos {
		if video.VideoID != video_id {
			continue
		}
		for _, s := range video.Segments {
			if s.ActionType == "" || s.ActionType == "skip" {
				segments = append(segments, cut.Segment{Category: s.Category, Start: s.Segment[0], End: s.Segment[1]})
			}
		}
	}
	return segments, nil
}
