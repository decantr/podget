package show

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"podget/internal/cut"
)

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func addVideo(t *testing.T, dir string, id string, timestamp int64, with_audio bool) {
	t.Helper()
	writeJSON(t, filepath.Join(dir, id+".info.json"), videoInfo{ID: id, Title: "Episode " + id, Timestamp: timestamp, Duration: 61.5})
	if with_audio {
		if err := os.WriteFile(filepath.Join(dir, id+".m4a"), []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefreshShowKeepsNewestAndDeletesTheRest(t *testing.T) {
	dir := t.TempDir()
	addVideo(t, dir, "old", 1_000, true)
	addVideo(t, dir, "mid", 2_000, true)
	addVideo(t, dir, "new", 3_000, true)

	show, err := Refresh(dir, Options{Keep: 2, MediaDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	if len(show.Episodes) != 2 || show.Episodes[0].ID != "new" || show.Episodes[1].ID != "mid" {
		t.Fatalf("episodes = %+v, want new then mid", show.Episodes)
	}
	for _, name := range []string{"old.info.json", filepath.Join(show.Folder, "1970-01-01 - Episode old.m4a")} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still exists", name)
		}
	}
	saved, err := Read(dir)
	if err != nil || len(saved.Episodes) != 2 {
		t.Fatalf("show.json has %d episodes (err %v), want 2", len(saved.Episodes), err)
	}
}

func TestRefreshShowSkipsEpisodesWithoutAudio(t *testing.T) {
	dir := t.TempDir()
	addVideo(t, dir, "done", 2_000, true)
	addVideo(t, dir, "partial", 3_000, false)

	show, err := Refresh(dir, Options{Keep: 10, MediaDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	if len(show.Episodes) != 1 || show.Episodes[0].ID != "done" {
		t.Fatalf("episodes = %+v, want only done", show.Episodes)
	}
	if show.Episodes[0].Size != 5 || show.Episodes[0].Duration != 61 {
		t.Errorf("size %d duration %d, want 5 and 61", show.Episodes[0].Size, show.Episodes[0].Duration)
	}
}

func TestRefreshShowReadsChannelInfo(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, playlist_info), playlistInfo{
		Title:   "Some Show - Videos",
		Channel: "Some Show",
		Thumbnails: []thumbnail{
			{ID: "banner_uncropped", URL: "https://img/banner", Width: 2000},
			{ID: "avatar_uncropped", URL: "https://img/avatar"},
		},
	})

	show, err := Refresh(dir, Options{Keep: 10, MediaDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	if show.Title != "Some Show" || show.Image != "https://img/avatar" {
		t.Errorf("title %q image %q, want channel name and avatar", show.Title, show.Image)
	}
}

func TestPickCoverPrefersWidestNonBanner(t *testing.T) {
	got := pickCover([]thumbnail{
		{ID: "0", URL: "small", Width: 100},
		{ID: "banner", URL: "banner", Width: 3000},
		{ID: "1", URL: "large", Width: 900},
	})
	if got != "large" {
		t.Errorf("pickCover = %q, want large", got)
	}
}

func TestPublishedAtFallsBackToUploadDate(t *testing.T) {
	got := publishedAt(videoInfo{UploadDate: "20261208"}, time.Time{})
	want := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("publishedAt = %v, want %v", got, want)
	}
}

func TestRefreshShowKeepZeroKeepsAll(t *testing.T) {
	dir := t.TempDir()
	addVideo(t, dir, "old", 1_000, true)
	addVideo(t, dir, "new", 2_000, true)

	show, err := Refresh(dir, Options{Keep: 0, MediaDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	if len(show.Episodes) != 2 {
		t.Errorf("kept %d episodes, want 2", len(show.Episodes))
	}
}

func TestRefreshShowCompactsLargeInfoFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.info.json")
	writeJSON(t, path, map[string]any{
		"id":                    "big",
		"title":                 "Big",
		"timestamp":             1000,
		"automatic_captions":    strings.Repeat("x", 100*1024),
		"sponsorblock_chapters": []map[string]any{{"category": "sponsor", "start_time": 1.5, "end_time": 9}},
	})
	if err := os.WriteFile(filepath.Join(dir, "big.m4a"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	show, err := Refresh(dir, Options{Keep: 10, MediaDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 1024 || !strings.Contains(string(data), `"sponsor"`) {
		t.Errorf("info file is %d bytes, want it compacted with the SponsorBlock cuts kept:\n%s", len(data), data)
	}
	if len(show.Episodes) != 1 || show.Episodes[0].Title != "Big" {
		t.Errorf("episodes = %+v", show.Episodes)
	}
}

func TestRefreshShowCutsOnceAndUsesTheNewLength(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "ep.info.json"), map[string]any{
		"id": "ep", "title": "Ep", "timestamp": 1000, "duration": 890,
		"sponsorblock_chapters": []map[string]any{{"category": "sponsor", "start_time": 162.3, "end_time": 265.4}},
	})
	if err := os.WriteFile(filepath.Join(dir, "ep.m4a"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	failing := func(string, []cut.Segment, float64) (float64, error) { calls++; return 0, errors.New("ffmpeg died") }
	working := func(_ string, segments []cut.Segment, uncut float64) (float64, error) {
		calls++
		return uncut - (segments[0].End - segments[0].Start), nil
	}

	Refresh(dir, Options{Keep: 10, Remove: failing, MediaDir: dir})
	Refresh(dir, Options{Keep: 10, Remove: working, MediaDir: dir})
	show, err := Refresh(dir, Options{Keep: 10, Remove: working, MediaDir: dir})

	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("remover called %d times, want a retry after the failure and then no more", calls)
	}
	if show.Episodes[0].Duration != 786 {
		t.Errorf("duration = %d, want 786 after the cut", show.Episodes[0].Duration)
	}
}

func TestRefreshMovesEpisodesIntoTheShowFolder(t *testing.T) {
	dir := t.TempDir()
	media := t.TempDir()
	writeJSON(t, filepath.Join(dir, "a.info.json"), map[string]any{"id": "a", "title": "Why Go? | Standup #81", "timestamp": 1_797_000_000})
	writeJSON(t, filepath.Join(dir, "b.info.json"), map[string]any{"id": "b", "title": "Bonus: Q&A", "upload_date": "20261204"})
	for _, id := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, id+".m4a"), []byte("audio "+id), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	options := Options{Keep: 1, MediaDir: media, Name: "The Standup", Numbered: true, Series: "Standup"}

	show, err := Refresh(dir, options)
	if err != nil {
		t.Fatal(err)
	}

	if show.Folder != "The Standup" || len(show.Episodes) != 1 {
		t.Fatalf("folder %q, %d episodes, want The Standup with keep 1", show.Folder, len(show.Episodes))
	}
	kept := show.Episodes[0]
	if kept.File != filepath.Join("The Standup", "0081 - Why Go.m4a") || kept.Number != 81 {
		t.Errorf("episode file %q number %d", kept.File, kept.Number)
	}
	if data, err := os.ReadFile(filepath.Join(media, kept.File)); err != nil || string(data) != "audio a" {
		t.Errorf("moved audio = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.m4a")); !os.IsNotExist(err) {
		t.Error("a.m4a is still in the download folder")
	}
	if _, err := os.Stat(filepath.Join(media, "The Standup", "2026-12-04 - Bonus - Q&A.m4a")); !os.IsNotExist(err) {
		t.Error("the episode past the keep limit was moved but not deleted")
	}

	again, err := Refresh(dir, options)
	if err != nil || len(again.Episodes) != 1 || again.Episodes[0].File != kept.File {
		t.Errorf("second refresh = %+v, %v, want the same file", again.Episodes, err)
	}
}

func TestRefreshAddsTheIDWhenANameIsTaken(t *testing.T) {
	dir := t.TempDir()
	media := t.TempDir()
	for _, id := range []string{"x1", "x2"} {
		writeJSON(t, filepath.Join(dir, id+".info.json"), map[string]any{"id": id, "title": "Same", "upload_date": "20261204"})
		if err := os.WriteFile(filepath.Join(dir, id+".m4a"), []byte(id), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	show, err := Refresh(dir, Options{MediaDir: media, Slug: "same"})
	if err != nil {
		t.Fatal(err)
	}

	files := []string{show.Episodes[0].File, show.Episodes[1].File}
	slices.Sort(files)
	want := []string{filepath.Join("same", "2026-12-04 - Same (x2).m4a"), filepath.Join("same", "2026-12-04 - Same.m4a")}
	if !slices.Equal(files, want) {
		t.Errorf("files = %q", files)
	}
}
