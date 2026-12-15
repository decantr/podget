package fetch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"podget/internal/cut"
	"podget/internal/show"
	"podget/internal/sponsorblock"
	"podget/internal/store"
)

func TestPrepareMakesTheFolders(t *testing.T) {
	data_dir := t.TempDir()
	media_dir := filepath.Join(t.TempDir(), "podcasts")
	f := New(nil, Config{DataDir: data_dir, MediaDir: media_dir, Ytdlp: "yt-dlp"})

	if err := f.Prepare(); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{filepath.Join(data_dir, "feeds"), media_dir} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s not created: %v", dir, err)
		}
	}
}

func TestMatchFilterOnlyNumberedEpisodesOfTheSeries(t *testing.T) {
	if got := matchFilter(store.Feed{}); got != "!is_live & live_status!=is_upcoming" {
		t.Errorf("plain feed filter = %q", got)
	}
	if got := matchFilter(store.Feed{Numbered: true, Series: "Standup"}); got != "!is_live & live_status!=is_upcoming & title~='(?i)Standup #[0-9]+'" {
		t.Errorf("numbered feed filter = %q", got)
	}
}

func TestYtdlpArgsEndWithSource(t *testing.T) {
	args := ytdlpArgs(store.Feed{Source: "-not-a-flag", Keep: 4, SponsorBlock: true})

	if got := args[len(args)-2:]; !slices.Equal(got, []string{"--", "-not-a-flag"}) {
		t.Errorf("args end with %q, want the source after --", got)
	}
	if i := slices.Index(args, "--playlist-end"); i < 0 || args[i+1] != "4" {
		t.Errorf("args = %q, want --playlist-end 4", args)
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--sponsorblock") }) {
		t.Errorf("args = %q, want no SponsorBlock flags: podget asks SponsorBlock itself when it publishes", args)
	}
}

func TestYtdlpArgsKeepZeroFetchesWholePlaylist(t *testing.T) {
	args := ytdlpArgs(store.Feed{Source: "https://x", Keep: 0})

	if slices.Contains(args, "--playlist-end") {
		t.Errorf("args = %q, want no --playlist-end", args)
	}
}

func TestYtdlpArgsStopEarlyOnlyAfterAFullRun(t *testing.T) {
	first := ytdlpArgs(store.Feed{Source: "https://x", Keep: 0})
	later := ytdlpArgs(store.Feed{Source: "https://x", Keep: 0, Complete: true})

	if slices.Contains(first, "--break-on-existing") {
		t.Error("first run stops at a known episode, so an interrupted backfill never finishes")
	}
	if !slices.Contains(later, "--break-on-existing") {
		t.Error("runs after a full one should stop at the first known episode")
	}
}

func TestLogLinesCallsBackPerItem(t *testing.T) {
	output := "[download] Downloading item 1 of 3\nERROR: [youtube] a: first\n[download] Downloading item 2 of 3\nERROR: [youtube] b: gone\n[download] Downloading item 3 of 3\n"
	calls := 0

	last_error := logLines("test", strings.NewReader(output), func() { calls++ })

	if calls != 3 || last_error != "ERROR: [youtube] b: gone" {
		t.Errorf("calls = %d, last error %q", calls, last_error)
	}
}

// A stand-in for yt-dlp: the script runs in the feed's download folder, like yt-dlp does
func newFakeFetcher(t *testing.T, script string) (*Fetcher, *store.Store) {
	t.Helper()
	return newFakeFetcherWith(t, script, store.Feed{Slug: "show", Name: "The Show", Source: "https://x", Keep: 10}, Config{})
}

func newFakeFetcherWith(t *testing.T, script string, feed store.Feed, config Config) (*Fetcher, *store.Store) {
	t.Helper()
	data_dir := t.TempDir()
	ytdlp := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(ytdlp, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	feeds, err := store.Open(filepath.Join(data_dir, "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := feeds.Add(feed); err != nil {
		t.Fatal(err)
	}
	config.DataDir = data_dir
	config.MediaDir = filepath.Join(data_dir, "media")
	config.Ytdlp = ytdlp
	f := New(feeds, config)
	if err := f.Prepare(); err != nil {
		t.Fatal(err)
	}
	return f, feeds
}

func TestFetchMovesTheEpisodeAndMarksTheFeedComplete(t *testing.T) {
	f, feeds := newFakeFetcher(t, `echo '[download] Downloading item 1 of 1'
printf '{"id": "vid1", "title": "First", "upload_date": "20261204"}' > vid1.info.json
printf 'audio' > vid1.m4a
`)

	f.fetchOne(context.Background(), "show")

	feed, _ := feeds.Get("show")
	if feed.LastError != "" || !feed.Complete {
		t.Errorf("last error %q, complete %v, want a clean, complete run", feed.LastError, feed.Complete)
	}
	if _, err := os.Stat(filepath.Join(f.MediaDir(), "The Show", "2026-12-04 - First.m4a")); err != nil {
		t.Errorf("episode not in the media folder: %v", err)
	}
}

func TestFetchTreatsExit101AsUpToDate(t *testing.T) {
	f, feeds := newFakeFetcher(t, `echo '[info] Encountered a video that is already in the archive, stopping due to --break-on-existing'
exit 101
`)

	f.fetchOne(context.Background(), "show")

	feed, _ := feeds.Get("show")
	if feed.LastError != "" || !feed.Complete {
		t.Errorf("last error %q, complete %v, want exit 101 to count as up to date", feed.LastError, feed.Complete)
	}
}

func TestFetchSavesTheErrorLine(t *testing.T) {
	f, feeds := newFakeFetcher(t, `echo '[download] Downloading item 1 of 1'
echo 'ERROR: [youtube] b: Video unavailable'
exit 1
`)

	f.fetchOne(context.Background(), "show")

	feed, _ := feeds.Get("show")
	if feed.LastError != "ERROR: [youtube] b: Video unavailable" || feed.Complete {
		t.Errorf("last error %q, complete %v, want the ERROR line and not complete", feed.LastError, feed.Complete)
	}
}

func TestDeleteDuringAFetchStopsItAndRemovesTheFiles(t *testing.T) {
	f, feeds := newFakeFetcher(t, "exec sleep 30\n")
	done := make(chan struct{})
	go func() {
		f.fetchOne(context.Background(), "show")
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for f.State("show") != "fetching" {
		if time.Now().After(deadline) {
			t.Fatal("the fetch never started")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := feeds.Remove("show"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteFeed("show"); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fetch did not stop after the feed was deleted")
	}
	if _, err := os.Stat(f.FeedDir("show")); !os.IsNotExist(err) {
		t.Error("the feed's folder is still there")
	}
}

func TestSaveCoverKeepsJPEGsOnceAndRefusesOtherTypes(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path == "/cover.png" {
			w.Header().Set("Content-Type", "image/png")
		} else {
			w.Header().Set("Content-Type", "image/jpeg")
		}
		w.Write([]byte("image"))
	}))
	defer server.Close()
	f := New(nil, Config{DataDir: t.TempDir(), MediaDir: t.TempDir(), Ytdlp: "yt-dlp"})
	jpeg := show.Show{Folder: "The Show", Image: server.URL + "/cover.jpg"}

	if err := f.saveCover(context.Background(), jpeg); err != nil {
		t.Fatal(err)
	}
	if err := f.saveCover(context.Background(), jpeg); err != nil {
		t.Fatal(err)
	}
	png_err := f.saveCover(context.Background(), show.Show{Folder: "Other", Image: server.URL + "/cover.png"})

	if data, err := os.ReadFile(filepath.Join(f.MediaDir(), "The Show", "The Show.jpg")); err != nil || string(data) != "image" {
		t.Errorf("cover = %q, %v", data, err)
	}
	if requests != 2 {
		t.Errorf("%d requests, want 2: an existing cover is not downloaded again", requests)
	}
	if png_err == nil {
		t.Error("a PNG cover was accepted, but it is saved as .jpg")
	}
	if _, err := os.Stat(filepath.Join(f.MediaDir(), "Other", "Other.jpg")); !os.IsNotExist(err) {
		t.Error("the PNG was saved as Other.jpg")
	}
}

func fakeSponsorBlock(t *testing.T, segments *string, requests *int) sponsorblock.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests++
		if *segments == "" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(*segments))
	}))
	t.Cleanup(server.Close)
	return sponsorblock.Client{BaseURL: server.URL, HTTP: server.Client()}
}

func newWaitingFetcher(t *testing.T, segments *string, requests *int) *Fetcher {
	t.Helper()
	return New(nil, Config{DataDir: t.TempDir(), MediaDir: t.TempDir(), SponsorBlock: fakeSponsorBlock(t, segments, requests), MaxWait: 24 * time.Hour})
}

func TestNewEpisodeWaitsUntilSegmentsLand(t *testing.T) {
	segments, requests := "", 0
	f := newWaitingFetcher(t, &segments, &requests)
	ready := f.segmentsFor(context.Background(), "show")

	_, before := ready("vid", time.Now())
	segments = `[{"videoID": "vid", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`
	f.asked["vid"] = answer{at: time.Now().Add(-ask_again)}
	found, after := ready("vid", time.Now())

	if before {
		t.Error("published before SponsorBlock had any segments")
	}
	if !after || len(found) != 1 || found[0].Category != "sponsor" {
		t.Errorf("after segments landed: %v, ready %v", found, after)
	}
}

func TestOldEpisodeWithoutSegmentsPublishesUncut(t *testing.T) {
	segments, requests := "", 0
	f := newWaitingFetcher(t, &segments, &requests)

	found, ready := f.segmentsFor(context.Background(), "show")("vid", time.Now().Add(-25*time.Hour))

	if !ready || found != nil {
		t.Errorf("segments %v, ready %v, want published uncut after the 24 h wait", found, ready)
	}
}

func TestSponsorBlockErrorKeepsANewEpisodeWaiting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer server.Close()
	f := New(nil, Config{SponsorBlock: sponsorblock.Client{BaseURL: server.URL, HTTP: server.Client()}, MaxWait: 24 * time.Hour})
	ready := f.segmentsFor(context.Background(), "show")

	_, recent := ready("new", time.Now())
	_, old := ready("old", time.Now().Add(-25*time.Hour))

	if recent {
		t.Error("an API error published a new episode uncut")
	}
	if !old {
		t.Error("an API error kept an episode past the 24 h wait from publishing")
	}
}

func TestSponsorBlockIsAskedAtMostEveryTenMinutes(t *testing.T) {
	segments, requests := "", 0
	f := newWaitingFetcher(t, &segments, &requests)
	ready := f.segmentsFor(context.Background(), "show")

	for range 5 {
		ready("vid", time.Now())
	}

	if requests != 1 {
		t.Errorf("%d requests for 5 refreshes within 10 minutes, want 1", requests)
	}
}

func TestHeldEpisodeIsCutAndPublishedWhenSegmentsLand(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	segments, requests := "", 0
	script := `echo '[download] Downloading item 1 of 1'
printf '{"id": "vid1", "title": "New", "timestamp": %s, "duration": 5}' "$(date +%s)" > vid1.info.json
` + ffmpeg + ` -v error -f lavfi -i sine=duration=5 -c:a aac vid1.m4a
`
	f, _ := newFakeFetcherWith(t, script, store.Feed{Slug: "show", Name: "The Show", Source: "https://x", SponsorBlock: true}, Config{
		Cutter:       cut.Cutter{FFmpeg: ffmpeg, FFprobe: ffprobe},
		SponsorBlock: fakeSponsorBlock(t, &segments, &requests),
		MaxWait:      24 * time.Hour,
	})

	f.fetchOne(context.Background(), "show")
	held, err := show.Read(f.FeedDir("show"))
	if err != nil {
		t.Fatal(err)
	}
	segments = `[{"videoID": "vid1", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`
	f.asked["vid1"] = answer{at: time.Now().Add(-ask_again)}
	f.publishWaiting(context.Background())
	published, err := show.Read(f.FeedDir("show"))
	if err != nil {
		t.Fatal(err)
	}

	if len(held.Episodes) != 0 || held.Waiting != 1 {
		t.Fatalf("after the fetch: %d episodes, %d waiting, want it held", len(held.Episodes), held.Waiting)
	}
	if len(published.Episodes) != 1 || published.Waiting != 0 {
		t.Fatalf("after segments landed: %d episodes, %d waiting, want it published", len(published.Episodes), published.Waiting)
	}
	// A steady tone has no quiet spot, so each cut edge can snap anywhere in its 0.6 s window
	if d := published.Episodes[0].Duration; d < 3 || d > 4 {
		t.Errorf("duration %d s, want 3 to 4: the 1 s sponsor segment cut from 5 s", d)
	}
}

func TestDeleteWhileClaimedWaitsForTheWorkToStop(t *testing.T) {
	f, feeds := newFakeFetcher(t, "")
	if err := os.MkdirAll(f.FeedDir("show"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, _, release, ok := f.claim(context.Background(), "show")
	if !ok {
		t.Fatal("claim refused a known feed")
	}

	if err := feeds.Remove("show"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteFeed("show"); err != nil {
		t.Fatal(err)
	}
	_, during := os.Stat(f.FeedDir("show"))
	release()
	_, after := os.Stat(f.FeedDir("show"))

	if ctx.Err() == nil {
		t.Error("the delete did not cancel the claimed work")
	}
	if during != nil {
		t.Error("the files were removed while the work was still running")
	}
	if !os.IsNotExist(after) {
		t.Error("the files are still there after the work stopped")
	}
}

func addHeldEpisode(t *testing.T, f *Fetcher) string {
	t.Helper()
	dir := f.FeedDir("show")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	info := fmt.Sprintf(`{"id": "vid1", "title": "New", "timestamp": %d}`, time.Now().Unix())
	if err := os.WriteFile(filepath.Join(dir, "vid1.info.json"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vid1.m4a"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	not_ready := func(string, time.Time) ([]cut.Segment, bool) { return nil, false }
	if _, err := show.Refresh(dir, show.Options{MediaDir: f.MediaDir(), Slug: "show", Segments: not_ready}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDeleteDuringPublishWaitingStopsItAndRemovesTheFiles(t *testing.T) {
	asked := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	f, feeds := newFakeFetcherWith(t, "", store.Feed{Slug: "show", Source: "https://x", SponsorBlock: true}, Config{
		SponsorBlock: sponsorblock.Client{BaseURL: server.URL, HTTP: server.Client()},
		MaxWait:      24 * time.Hour,
	})
	dir := addHeldEpisode(t, f)
	done := make(chan struct{})
	go func() {
		f.publishWaiting(context.Background())
		close(done)
	}()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("publishWaiting never asked SponsorBlock about the held episode")
	}

	if err := feeds.Remove("show"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteFeed("show"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("publishWaiting did not stop after the feed was deleted")
	}

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the feed's folder is still there after publishWaiting stopped")
	}
}

func TestFoundSegmentsAreReusedWithinTenMinutes(t *testing.T) {
	segments, requests := `[{"videoID": "vid", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`, 0
	f := newWaitingFetcher(t, &segments, &requests)
	ready := f.segmentsFor(context.Background(), "show")

	first, _ := ready("vid", time.Now())
	segments = ""
	again, still_ready := ready("vid", time.Now())

	if len(first) != 1 || !slices.Equal(again, first) || !still_ready {
		t.Errorf("retry got %v, ready %v, want the first answer %v: SponsorBlock now has none, so only a reused answer passes", again, still_ready, first)
	}
}

func TestPublishWaitingStaysOutWhileAFetchRuns(t *testing.T) {
	segments, requests := `[{"videoID": "vid1", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`, 0
	f, _ := newFakeFetcherWith(t, "", store.Feed{Slug: "show", Source: "https://x", SponsorBlock: true}, Config{
		SponsorBlock: fakeSponsorBlock(t, &segments, &requests),
		MaxWait:      24 * time.Hour,
	})
	dir := addHeldEpisode(t, f)
	f.work.Lock()

	f.publishWaiting(context.Background())
	f.work.Unlock()

	if requests != 0 {
		t.Errorf("%d SponsorBlock requests while a fetch held the feed, want 0", requests)
	}
	details, err := show.Read(dir)
	if err != nil || details.Waiting != 1 {
		t.Errorf("waiting = %d (err %v), want the episode still held for the running fetch to handle", details.Waiting, err)
	}
}

func TestOldAnswersAreForgotten(t *testing.T) {
	segments, requests := "", 0
	f := newWaitingFetcher(t, &segments, &requests)
	f.asked["published"] = answer{at: time.Now().Add(-25 * time.Hour)}
	f.asked["waiting"] = answer{at: time.Now().Add(-20 * time.Minute)}

	f.segmentsFor(context.Background(), "show")("new", time.Now())

	if _, kept := f.asked["published"]; kept {
		t.Error("an answer from 25 h ago is still kept; the map would grow for as long as the server runs")
	}
	if _, kept := f.asked["waiting"]; !kept {
		t.Error("a held episode's recent answer was forgotten, so a failed re-ask could not fall back to it")
	}
}

func TestAFailedReAskKeepsTheLastSegments(t *testing.T) {
	failing := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`[{"videoID": "vid", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`))
	}))
	defer server.Close()
	f := New(nil, Config{SponsorBlock: sponsorblock.Client{BaseURL: server.URL, HTTP: server.Client()}, MaxWait: 24 * time.Hour})
	ready := f.segmentsFor(context.Background(), "show")
	first, _ := ready("vid", time.Now())
	stored := f.asked["vid"]
	stored.at = time.Now().Add(-ask_again)
	f.asked["vid"] = stored
	failing = true

	again, still_ready := ready("vid", time.Now())

	if len(first) != 1 || !slices.Equal(again, first) || !still_ready {
		t.Errorf("after a failed re-ask: %v, ready %v; want the last segments %v and still ready", again, still_ready, first)
	}
}

func TestTheDeadlineAsksOnceMoreBeforePublishingUncut(t *testing.T) {
	segments, requests := `[{"videoID": "vid", "segments": [{"category": "sponsor", "segment": [1, 2]}]}]`, 0
	f := newWaitingFetcher(t, &segments, &requests)
	f.asked["vid"] = answer{at: time.Now().Add(-time.Minute)}
	ready := f.segmentsFor(context.Background(), "show")
	day_old := time.Now().Add(-25 * time.Hour)

	found, published := ready("vid", day_old)
	ready("vid", day_old)

	if !published || len(found) != 1 {
		t.Errorf("at the deadline got %v, ready %v; want the segments that landed since the last empty answer", found, published)
	}
	if requests != 1 {
		t.Errorf("%d requests, want exactly one last ask at the deadline", requests)
	}
}

func TestTheLastAskAtTheDeadlineHappensOnce(t *testing.T) {
	segments, requests := "", 0
	f := newWaitingFetcher(t, &segments, &requests)
	f.asked["vid"] = answer{at: time.Now().Add(-time.Minute)}
	ready := f.segmentsFor(context.Background(), "show")
	day_old := time.Now().Add(-25 * time.Hour)

	for range 3 {
		if _, published := ready("vid", day_old); !published {
			t.Fatal("an episode past the deadline was not published")
		}
	}

	if requests != 1 {
		t.Errorf("%d requests while a failing publish is retried, want 1 last ask", requests)
	}
}
