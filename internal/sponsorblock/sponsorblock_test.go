package sponsorblock

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"podget/internal/cut"
)

func TestSegmentsAsksByHashPrefixAndKeepsOnlyThisVideo(t *testing.T) {
	var path, query, categories string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		query = r.URL.RawQuery
		categories = r.URL.Query().Get("categories")
		w.Write([]byte(`[
			{"videoID": "other", "segments": [{"category": "sponsor", "actionType": "skip", "segment": [1, 2]}]},
			{"videoID": "UeWrLgSoDUI", "segments": [
				{"category": "sponsor", "actionType": "skip", "segment": [162.31, 265.42]},
				{"category": "sponsor", "actionType": "mute", "segment": [300, 310]},
				{"category": "interaction", "actionType": "skip", "segment": [870.3, 890]}
			]}
		]`))
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, HTTP: server.Client()}

	segments, err := client.Segments(context.Background(), "UeWrLgSoDUI")

	if err != nil {
		t.Fatal(err)
	}
	want := []cut.Segment{
		{Category: "sponsor", Start: 162.31, End: 265.42},
		{Category: "interaction", Start: 870.3, End: 890},
	}
	if !slices.Equal(segments, want) {
		t.Errorf("segments = %v, want %v", segments, want)
	}
	// d9c7 is the first 4 hex characters of sha256("UeWrLgSoDUI")
	if path != "/api/skipSegments/d9c7" {
		t.Errorf("path = %q, want /api/skipSegments/d9c7", path)
	}
	if strings.Contains(query, "UeWrLgSoDUI") {
		t.Errorf("query %q sends the video ID", query)
	}
	if categories != `["sponsor","selfpromo","interaction"]` {
		t.Errorf("categories = %q, want sponsor, selfpromo and interaction", categories)
	}
}

func TestSegmentsNotFoundMeansNone(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	segments, err := Client{BaseURL: server.URL, HTTP: server.Client()}.Segments(context.Background(), "abc")

	if err != nil || segments != nil {
		t.Errorf("Segments = %v, %v, want none and no error", segments, err)
	}
}

func TestSegmentsServerErrorIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "busy", http.StatusTooManyRequests)
	}))
	defer server.Close()

	if _, err := (Client{BaseURL: server.URL, HTTP: server.Client()}).Segments(context.Background(), "abc"); err == nil {
		t.Error("a 429 was treated as no segments, so the episode would publish uncut")
	}
}
