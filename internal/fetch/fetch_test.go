package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"podget/internal/cut"
	"podget/internal/show"
	"podget/internal/store"
)

func TestPrepareMakesTheFolders(t *testing.T) {
	data_dir := t.TempDir()
	media_dir := filepath.Join(t.TempDir(), "podcasts")
	f := New(nil, data_dir, media_dir, "yt-dlp", cut.Cutter{})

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
	if !slices.Contains(args, "--sponsorblock-mark") {
		t.Errorf("args = %q, want --sponsorblock-mark", args)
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
	data_dir := t.TempDir()
	ytdlp := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(ytdlp, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	feeds, err := store.Open(filepath.Join(data_dir, "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := feeds.Add(store.Feed{Slug: "show", Name: "The Show", Source: "https://x", Keep: 10}); err != nil {
		t.Fatal(err)
	}
	f := New(feeds, data_dir, filepath.Join(data_dir, "media"), ytdlp, cut.Cutter{})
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
	f := New(nil, t.TempDir(), t.TempDir(), "yt-dlp", cut.Cutter{})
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
