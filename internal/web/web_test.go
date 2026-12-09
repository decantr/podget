package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"podget/internal/cut"
	"podget/internal/fetch"
	"podget/internal/show"
	"podget/internal/store"
)

type testApp struct {
	handler http.Handler
	store   *store.Store
	fetcher *fetch.Fetcher
}

func newTestApp(t *testing.T) testApp {
	t.Helper()
	data_dir := t.TempDir()
	feeds, err := store.Open(filepath.Join(data_dir, "feeds.json"))
	if err != nil {
		t.Fatal(err)
	}
	fetcher := fetch.New(feeds, data_dir, filepath.Join(data_dir, "media"), "yt-dlp", cut.Cutter{})
	return testApp{handler: New(feeds, fetcher, ""), store: feeds, fetcher: fetcher}
}

// Adds a feed with one downloaded episode, abc.m4a
func (a testApp) addFeedWithEpisode(t *testing.T, slug string) string {
	t.Helper()
	if err := a.store.Add(store.Feed{Slug: slug, Source: "https://x", Keep: 1}); err != nil {
		t.Fatal(err)
	}
	dir := a.fetcher.FeedDir(slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"abc.info.json": `{"id": "abc", "title": "Episode", "timestamp": 1000}`,
		"abc.m4a":       "audio",
		"archive.txt":   "youtube abc\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := show.Refresh(dir, show.Options{Keep: 1, MediaDir: a.fetcher.MediaDir(), Slug: slug}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func postForm(handler http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAddFeedQueuesFetch(t *testing.T) {
	app := newTestApp(t)

	response := postForm(app.handler, "/feeds", url.Values{"name": {" Foo "}, "source": {"https://www.youtube.com/@foo"}, "keep": {"3"}})

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	feed, ok := app.store.Get("foo")
	if !ok || feed.Keep != 3 {
		t.Fatalf("feed = %+v, found %v", feed, ok)
	}
	if app.fetcher.State("foo") != "queued" {
		t.Errorf("state = %q, want queued", app.fetcher.State("foo"))
	}
}

func TestAddFeedRejectsNonHTTPSource(t *testing.T) {
	app := newTestApp(t)

	response := postForm(app.handler, "/feeds", url.Values{"name": {"foo"}, "source": {"file:///etc/passwd"}})

	if response.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", response.Code)
	}
	if _, ok := app.store.Get("foo"); ok {
		t.Error("feed was added")
	}
}

func TestFeedURLsUseForwardedHost(t *testing.T) {
	app := newTestApp(t)
	app.addFeedWithEpisode(t, "foo")
	request := httptest.NewRequest("GET", "/foo/feed.xml", nil)
	request.Host = "pod.example.ts.net"
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()

	app.handler.ServeHTTP(response, request)

	if !strings.Contains(response.Body.String(), `url="https://pod.example.ts.net/foo/abc.m4a"`) {
		t.Errorf("feed has no https enclosure URL:\n%s", response.Body)
	}
}

func TestMediaServesOnlyAudio(t *testing.T) {
	app := newTestApp(t)
	app.addFeedWithEpisode(t, "foo")

	for path, want := range map[string]int{
		"/foo/abc.m4a":       http.StatusOK,
		"/foo/abc.info.json": http.StatusNotFound,
		"/foo/archive.txt":   http.StatusNotFound,
		"/bar/abc.m4a":       http.StatusNotFound,
		"/foo/zzz.m4a":       http.StatusNotFound,
	} {
		response := httptest.NewRecorder()
		app.handler.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != want {
			t.Errorf("GET %s = %d, want %d", path, response.Code, want)
		}
	}
}

func TestDeleteFeedRemovesFiles(t *testing.T) {
	app := newTestApp(t)
	dir := app.addFeedWithEpisode(t, "foo")

	response := postForm(app.handler, "/feeds/foo/delete", nil)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", response.Code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("feed folder still exists")
	}
	if _, err := os.Stat(filepath.Join(app.fetcher.MediaDir(), "foo")); !os.IsNotExist(err) {
		t.Error("the show's media folder still exists")
	}
}

func TestAddFeedTakesAnyName(t *testing.T) {
	app := newTestApp(t)

	response := postForm(app.handler, "/feeds", url.Values{"name": {"In Deep Geek"}, "source": {"https://www.youtube.com/@InDeepGeek"}, "keep": {"0"}})

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	feed, ok := app.store.Get("in-deep-geek")
	if !ok {
		t.Fatalf("no feed at in-deep-geek, have %+v", app.store.List())
	}
	if feed.Name != "In Deep Geek" || feed.Keep != 0 {
		t.Errorf("feed = %+v, want the name kept and keep 0", feed)
	}
}

func TestAddFeedNamesFromHandle(t *testing.T) {
	app := newTestApp(t)

	postForm(app.handler, "/feeds", url.Values{"source": {"https://www.youtube.com/@InDeepGeek/videos"}})

	if _, ok := app.store.Get("indeepgeek"); !ok {
		t.Fatalf("no feed at indeepgeek, have %+v", app.store.List())
	}
}

func TestAddFeedRejectsTakenName(t *testing.T) {
	app := newTestApp(t)
	postForm(app.handler, "/feeds", url.Values{"name": {"show"}, "source": {"https://www.youtube.com/@a"}})

	response := postForm(app.handler, "/feeds", url.Values{"name": {"Show!"}, "source": {"https://www.youtube.com/@b"}})

	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "/show/ already exists") {
		t.Errorf("status = %d, want 400 naming /show/", response.Code)
	}
}

func TestParseSourceAddsVideosTab(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.youtube.com/@InDeepGeek":          "https://www.youtube.com/@InDeepGeek/videos",
		"https://youtube.com/channel/UC123/":           "https://youtube.com/channel/UC123/videos",
		"https://www.youtube.com/@InDeepGeek/streams":  "https://www.youtube.com/@InDeepGeek/streams",
		"https://www.youtube.com/playlist?list=PL123":  "https://www.youtube.com/playlist?list=PL123",
		" https://www.youtube.com/@InDeepGeek/videos ": "https://www.youtube.com/@InDeepGeek/videos",
	} {
		source, err := parseSource(raw)
		if err != nil {
			t.Errorf("parseSource(%q): %v", raw, err)
			continue
		}
		if source.String() != want {
			t.Errorf("parseSource(%q) = %q, want %q", raw, source, want)
		}
	}
}

func TestDeleteFeedKeepsFilesItDidNotMake(t *testing.T) {
	app := newTestApp(t)
	app.addFeedWithEpisode(t, "foo")
	mine := filepath.Join(app.fetcher.MediaDir(), "foo", "added by hand.mp3")
	if err := os.WriteFile(mine, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	postForm(app.handler, "/feeds/foo/delete", nil)

	if _, err := os.Stat(mine); err != nil {
		t.Errorf("deleting the feed removed a file podget did not make: %v", err)
	}
}

func TestUpAnswersOK(t *testing.T) {
	app := newTestApp(t)
	response := httptest.NewRecorder()

	app.handler.ServeHTTP(response, httptest.NewRequest("GET", "/up", nil))

	if response.Code != http.StatusOK {
		t.Errorf("GET /up = %d, want 200", response.Code)
	}
}
