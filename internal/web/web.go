package web

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"podget/internal/fetch"
	"podget/internal/rss"
	"podget/internal/show"
	"podget/internal/store"
)

//go:embed templates/index.html
var web_files embed.FS

var index_template = template.Must(template.New("index.html").Funcs(template.FuncMap{
	"ago": ago,
}).ParseFS(web_files, "templates/index.html"))

const default_keep = 0

type server struct {
	store    *store.Store
	fetcher  *fetch.Fetcher
	base_url string
}

type feedRow struct {
	store.Feed
	Title    string
	URL      string
	Episodes int
	Waiting  int
	Latest   string
	State    string
}

type indexPage struct {
	Feeds []feedRow
	Busy  bool
	Error string
	Form  store.Feed
}

func New(feeds *store.Store, fetcher *fetch.Fetcher, base_url string) http.Handler {
	s := &server{store: feeds, fetcher: fetcher, base_url: base_url}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /up", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("POST /feeds", s.handleAdd)
	mux.HandleFunc("POST /feeds/{slug}/refresh", s.handleRefresh)
	mux.HandleFunc("POST /feeds/{slug}/delete", s.handleDelete)
	mux.HandleFunc("GET /{slug}/feed.xml", s.handleFeed)
	mux.HandleFunc("GET /{slug}/{file}", s.handleMedia)
	// No login, so any web page could otherwise post a form here from a tailnet browser
	return logRequests(http.NewCrossOriginProtection().Handler(mux))
}

// Behind a reverse proxy the request host is the public name, so feeds need no configured URL
func (s *server) baseURL(r *http.Request) string {
	if s.base_url != "" {
		return strings.TrimRight(s.base_url, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	host := r.Host
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
		host = forwarded
	}
	return scheme + "://" + host
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.renderIndex(w, r, http.StatusOK, indexPage{Form: store.Feed{Keep: default_keep, SponsorBlock: true}})
}

func (s *server) renderIndex(w http.ResponseWriter, r *http.Request, status int, page indexPage) {
	base := s.baseURL(r)
	for _, feed := range s.store.List() {
		row := feedRow{
			Feed:  feed,
			URL:   base + "/" + feed.Slug + "/feed.xml",
			State: s.fetcher.State(feed.Slug),
		}
		details, err := show.Read(s.fetcher.FeedDir(feed.Slug))
		if err != nil {
			log.Printf("%s: reading show: %v", feed.Slug, err)
		}
		row.Title = show.Title(feed.Name, details.Title, feed.Slug)
		row.Episodes = len(details.Episodes)
		row.Waiting = details.Waiting
		if row.Episodes > 0 {
			row.Latest = details.Episodes[0].Title
		}
		if row.State != "" {
			page.Busy = true
		}
		page.Feeds = append(page.Feeds, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := index_template.Execute(w, page); err != nil {
		log.Printf("render index: %v", err)
	}
}

func (s *server) handleAdd(w http.ResponseWriter, r *http.Request) {
	keep, err := strconv.Atoi(strings.TrimSpace(r.FormValue("keep")))
	if err != nil {
		keep = default_keep
	}
	feed := store.Feed{
		Name:         strings.TrimSpace(r.FormValue("name")),
		Keep:         keep,
		SponsorBlock: r.FormValue("sponsorblock") == "on",
		Numbered:     r.FormValue("numbered") == "on",
		Series:       strings.TrimSpace(r.FormValue("series")),
		Added:        time.Now().UTC(),
	}
	source, err := parseSource(r.FormValue("source"))
	if err == nil {
		feed.Source = source.String()
		if feed.Name == "" {
			feed.Name = channelHandle(source)
		}
		feed.Slug = store.Slugify(feed.Name)
		err = s.store.Add(feed)
	}
	if errors.Is(err, store.ErrFeedExists) {
		err = fmt.Errorf("a feed at /%s/ already exists, pick another name", feed.Slug)
	}
	if err != nil {
		feed.Source = r.FormValue("source")
		s.renderIndex(w, r, http.StatusBadRequest, indexPage{Error: err.Error(), Form: feed})
		return
	}
	log.Printf("%s: added %s", feed.Slug, feed.Source)
	s.fetcher.Enqueue(feed.Slug)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var channel_path = regexp.MustCompile(`^/(@[^/]+|channel/[^/]+|c/[^/]+|user/[^/]+)/?$`)

// A bare channel URL makes yt-dlp fetch the Videos, Shorts and Live tabs as separate lists, so it gets /videos
func parseSource(raw string) (*url.URL, error) {
	source, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (source.Scheme != "https" && source.Scheme != "http") || source.Host == "" {
		return nil, errors.New("source must be an http or https URL")
	}
	host := strings.TrimPrefix(source.Hostname(), "www.")
	if (host == "youtube.com" || host == "m.youtube.com") && channel_path.MatchString(source.Path) {
		source.Path = strings.TrimSuffix(source.Path, "/") + "/videos"
	}
	return source, nil
}

func channelHandle(source *url.URL) string {
	for _, part := range strings.Split(source.Path, "/") {
		if strings.HasPrefix(part, "@") {
			return strings.TrimPrefix(part, "@")
		}
	}
	return ""
}

func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.store.Get(slug); !ok {
		http.NotFound(w, r)
		return
	}
	s.fetcher.Enqueue(slug)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) handleDelete(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.store.Get(slug); !ok {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Remove(slug); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.fetcher.DeleteFeed(slug); err != nil {
		log.Printf("%s: deleting files: %v", slug, err)
	}
	log.Printf("%s: deleted", slug)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) handleFeed(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	feed, ok := s.store.Get(slug)
	if !ok {
		http.NotFound(w, r)
		return
	}
	details, err := show.Read(s.fetcher.FeedDir(slug))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	details.Title = show.Title(feed.Name, details.Title, slug)
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	if err := rss.Write(w, details, s.baseURL(r)+"/"+slug); err != nil {
		log.Printf("%s: writing feed: %v", slug, err)
	}
}

func (s *server) handleMedia(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	id, is_audio := strings.CutSuffix(r.PathValue("file"), show.MediaExt)
	if _, ok := s.store.Get(slug); !ok || !is_audio {
		http.NotFound(w, r)
		return
	}
	details, err := show.Read(s.fetcher.FeedDir(slug))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	index := slices.IndexFunc(details.Episodes, func(e show.Episode) bool { return e.ID == id })
	if index < 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", show.MediaType)
	http.ServeFile(w, r, filepath.Join(s.fetcher.MediaDir(), details.Episodes[index].File))
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/up" {
			next.ServeHTTP(w, r)
			return
		}
		log.Printf("%s %s %q", r.Method, r.URL.Path, r.UserAgent())
		next.ServeHTTP(w, r)
	})
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d ago"
}
