package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreSavesAndReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feeds.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Add(Feed{Slug: "foo", Source: "https://youtube.com/@foo", Keep: 5}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetResult("foo", time.Unix(100, 0), errors.New("boom")); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	feed, ok := reloaded.Get("foo")
	if !ok || feed.Keep != 5 || feed.LastError != "boom" {
		t.Fatalf("reloaded feed = %+v, found %v", feed, ok)
	}
}

func TestStoreRejectsDuplicateAndBadFeeds(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	good := Feed{Slug: "foo", Source: "https://youtube.com/@foo", Keep: 5}
	if err := s.Add(good); err != nil {
		t.Fatal(err)
	}

	if err := s.Add(good); !errors.Is(err, ErrFeedExists) {
		t.Errorf("duplicate add: err = %v, want ErrFeedExists", err)
	}
	for _, bad := range []Feed{
		{Slug: "Foo", Source: "x", Keep: 5},
		{Slug: "../x", Source: "x", Keep: 5},
		{Slug: "-x", Source: "x", Keep: 5},
		{Slug: "bar", Source: "", Keep: 5},
		{Slug: "bar", Source: "x", Keep: -1},
		{Slug: "bar", Source: "x", Keep: 1, Series: "a'b"},
	} {
		if err := s.Add(bad); err == nil {
			t.Errorf("add(%+v) succeeded, want an error", bad)
		}
	}
}

func TestStoreRemove(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(Feed{Slug: "foo", Source: "x", Keep: 1}); err != nil {
		t.Fatal(err)
	}

	if err := s.Remove("foo"); err != nil {
		t.Fatal(err)
	}

	if _, ok := s.Get("foo"); ok {
		t.Error("foo still in store")
	}
}

func TestSlugify(t *testing.T) {
	for name, want := range map[string]string{
		"In Deep Geek":          "in-deep-geek",
		"  The  Show!! (2026) ": "the-show-2026",
		"Café Talk":             "caf-talk",
		"???":                   "",
	} {
		if got := Slugify(name); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestSetResultMarksCompleteAfterAFullRun(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(Feed{Slug: "foo", Source: "x", Keep: 1}); err != nil {
		t.Fatal(err)
	}

	s.SetResult("foo", time.Unix(1, 0), errors.New("interrupted"))
	interrupted, _ := s.Get("foo")
	s.SetResult("foo", time.Unix(2, 0), nil)
	s.SetResult("foo", time.Unix(3, 0), errors.New("later failure"))
	later, _ := s.Get("foo")

	if interrupted.Complete {
		t.Error("an interrupted run marked the feed complete")
	}
	if !later.Complete {
		t.Error("a failure after a full run cleared complete")
	}
}
