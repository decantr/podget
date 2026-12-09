package fetch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"podget/internal/atomicfile"
	"podget/internal/cut"
	"podget/internal/naming"
	"podget/internal/show"
	"podget/internal/store"
)

const fetch_timeout = 3 * time.Hour

const sponsor_categories = "sponsor,selfpromo,interaction"

type Fetcher struct {
	store     *store.Store
	data_dir  string
	media_dir string
	ytdlp     string
	cutter    cut.Cutter
	queue     chan string

	mu      sync.Mutex
	pending map[string]bool
	running string
	cancel  context.CancelFunc
}

func New(s *store.Store, data_dir string, media_dir string, ytdlp string, cutter cut.Cutter) *Fetcher {
	return &Fetcher{
		store:     s,
		data_dir:  data_dir,
		media_dir: media_dir,
		ytdlp:     ytdlp,
		cutter:    cutter,
		queue:     make(chan string, 256),
		pending:   map[string]bool{},
	}
}

func (f *Fetcher) FeedDir(slug string) string {
	return filepath.Join(f.data_dir, "feeds", slug)
}

func (f *Fetcher) MediaDir() string {
	return f.media_dir
}

func (f *Fetcher) Prepare() error {
	for _, dir := range []string{filepath.Join(f.data_dir, "feeds"), f.media_dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (f *Fetcher) Enqueue(slug string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending[slug] {
		return
	}
	select {
	case f.queue <- slug:
		f.pending[slug] = true
	default:
		log.Printf("queue full, skipping %s", slug)
	}
}

func (f *Fetcher) EnqueueAll() {
	for _, feed := range f.store.List() {
		f.Enqueue(feed.Slug)
	}
}

func (f *Fetcher) State(slug string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == slug {
		return "fetching"
	}
	if f.pending[slug] {
		return "queued"
	}
	return ""
}

// Call after removing the feed from the store; a running fetch deletes the folder once yt-dlp has exited
func (f *Fetcher) DeleteFeed(slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == slug {
		f.cancel()
		return nil
	}
	return f.removeFiles(slug)
}

// Removes only files podget made: the media folder is shared, e.g. with podcasts added by hand
func (f *Fetcher) removeFiles(slug string) error {
	details, err := show.Read(f.FeedDir(slug))
	if err != nil {
		return err
	}
	if details.Folder != "" {
		for _, episode := range details.Episodes {
			os.Remove(filepath.Join(f.media_dir, episode.File))
		}
		os.Remove(f.coverPath(details.Folder))
		os.Remove(filepath.Join(f.media_dir, details.Folder))
	}
	return os.RemoveAll(f.FeedDir(slug))
}

// One feed at a time: parallel yt-dlp runs make YouTube rate-limit sooner
func (f *Fetcher) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case slug := <-f.queue:
			f.fetchOne(ctx, slug)
		}
	}
}

func (f *Fetcher) Schedule(ctx context.Context, interval time.Duration) {
	f.EnqueueAll()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.updateYtdlp(ctx)
			f.EnqueueAll()
		}
	}
}

// Standalone yt-dlp builds update themselves; a packaged one refuses, which is fine
func (f *Fetcher) updateYtdlp(ctx context.Context) {
	cmd := exec.CommandContext(ctx, f.ytdlp, "--update")
	output, err := cmd.CombinedOutput()
	last := lastLine(string(output))
	if err != nil {
		log.Printf("yt-dlp update: %v: %s", err, last)
		return
	}
	log.Printf("yt-dlp update: %s", last)
}

func (f *Fetcher) fetchOne(parent context.Context, slug string) {
	ctx, cancel := context.WithTimeout(parent, fetch_timeout)
	defer cancel()

	f.mu.Lock()
	delete(f.pending, slug)
	feed, ok := f.store.Get(slug)
	if !ok {
		f.mu.Unlock()
		return
	}
	f.running = slug
	f.cancel = cancel
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		f.running = ""
		f.cancel = nil
		f.mu.Unlock()
		if _, still_there := f.store.Get(slug); !still_there {
			if err := f.removeFiles(slug); err != nil {
				log.Printf("%s: deleting files: %v", slug, err)
			}
		}
	}()

	started := time.Now()
	log.Printf("%s: fetching %s", slug, feed.Source)
	err := f.download(ctx, feed)
	if _, still_there := f.store.Get(slug); !still_there {
		log.Printf("%s: feed was deleted, removing its files", slug)
		return
	}

	refreshed, show_err := show.Refresh(f.FeedDir(slug), f.options(ctx, feed))
	if show_err != nil {
		err = errors.Join(err, show_err)
	}
	if err := f.saveCover(ctx, refreshed); err != nil {
		log.Printf("%s: saving cover: %v", slug, err)
	}
	if err != nil {
		log.Printf("%s: %v", slug, err)
	}
	log.Printf("%s: %d episodes, took %s", slug, len(refreshed.Episodes), time.Since(started).Round(time.Second))
	if err := f.store.SetResult(slug, started, err); err != nil {
		log.Printf("%s: saving result: %v", slug, err)
	}
}

func ytdlpArgs(feed store.Feed) []string {
	args := []string{
		"--download-archive", "archive.txt",
		"--format", "bestaudio[ext=m4a]/bestaudio",
		"--extract-audio", "--audio-format", "m4a",
		"--write-info-json",
		"--output", "%(id)s.%(ext)s",
		"--output", "pl_infojson:" + show.ChannelInfo,
		"--match-filters", matchFilter(feed),
		// A 644-episode backfill without pauses got rate-limited by YouTube after about 440 downloads
		"--sleep-requests", "1",
		"--sleep-interval", "5",
		"--max-sleep-interval", "15",
		"--no-progress",
		"--newline",
	}
	// Newest come first, so stopping at a known episode before one full run would strand the backfill
	if feed.Complete {
		args = append(args, "--break-on-existing")
	}
	if feed.Keep > 0 {
		args = append(args, "--playlist-end", strconv.Itoa(feed.Keep))
	}
	if feed.SponsorBlock {
		// Only marked: yt-dlp cuts exactly at SponsorBlock's times, which can leave the start of a sponsor read in
		args = append(args, "--sponsorblock-mark", sponsor_categories)
	}
	return append(args, "--", feed.Source)
}

func (f *Fetcher) download(ctx context.Context, feed store.Feed) error {
	dir := f.FeedDir(feed.Slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, f.ytdlp, ytdlpArgs(feed)...)
	cmd.Dir = dir
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start yt-dlp: %w", err)
	}
	// yt-dlp starts the next item only after the last one is fully processed, so that is when the feed can grow
	last_error := logLines(feed.Slug, pipe, func() {
		if _, err := show.Refresh(dir, f.options(ctx, feed)); err != nil {
			log.Printf("%s: updating feed: %v", feed.Slug, err)
		}
	})
	err = cmd.Wait()

	// yt-dlp exits 101 when --break-on-existing stops it, which means it is up to date
	var exit_err *exec.ExitError
	if errors.As(err, &exit_err) && exit_err.ExitCode() == 101 {
		return nil
	}
	if err != nil && last_error != "" {
		return errors.New(last_error)
	}
	return err
}

func (f *Fetcher) options(ctx context.Context, feed store.Feed) show.Options {
	return show.Options{
		Keep:     feed.Keep,
		Remove:   f.remover(ctx, feed.Slug),
		MediaDir: f.media_dir,
		Name:     feed.Name,
		Slug:     feed.Slug,
		Numbered: feed.Numbered,
		Series:   feed.Series,
	}
}

func matchFilter(feed store.Feed) string {
	filter := "!is_live & live_status!=is_upcoming"
	if feed.Numbered {
		filter += " & title~='" + naming.TitleFilter(feed.Series) + "'"
	}
	return filter
}

// Same layout as podcasts added by hand: the show's cover sits in its folder as "<Show>.jpg"
func (f *Fetcher) coverPath(folder string) string {
	return filepath.Join(f.media_dir, folder, folder+".jpg")
}

func (f *Fetcher) saveCover(ctx context.Context, details show.Show) error {
	path := f.coverPath(details.Folder)
	if details.Image == "" || details.Folder == "" {
		return nil
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, "GET", details.Image, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/jpeg" {
		return fmt.Errorf("cover %s: %s, %s", details.Image, response.Status, response.Header.Get("Content-Type"))
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 20<<20))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(path, data)
}

func (f *Fetcher) remover(ctx context.Context, slug string) show.Remover {
	return func(path string, segments []cut.Segment, uncut_duration float64) (float64, error) {
		length, did_cut, err := f.cutter.Remove(ctx, path, segments, uncut_duration)
		if did_cut {
			log.Printf("%s: cut %.0f s of sponsor segments from %s", slug, uncut_duration-length, filepath.Base(path))
		}
		return length, err
	}
}

func logLines(slug string, r io.Reader, on_next_item func()) string {
	last_error := ""
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		log.Printf("%s: %s", slug, line)
		if strings.HasPrefix(line, "ERROR:") {
			last_error = line
		}
		if strings.HasPrefix(line, "[download] Downloading item ") {
			on_next_item()
		}
	}
	return last_error
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
