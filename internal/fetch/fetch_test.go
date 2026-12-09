package fetch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"podget/internal/cut"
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
	output := "[download] Downloading item 1 of 3\n[download] Destination: a.m4a\n[download] Downloading item 2 of 3\nERROR: [youtube] b: gone\n[download] Downloading item 3 of 3\n"
	calls := 0

	last_error := logLines("test", strings.NewReader(output), func() { calls++ })

	if calls != 3 || last_error != "ERROR: [youtube] b: gone" {
		t.Errorf("calls = %d, last error %q", calls, last_error)
	}
}
