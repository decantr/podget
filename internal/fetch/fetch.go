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
	"podget/internal/sponsorblock"
	"podget/internal/store"
)

const fetch_timeout = 3 * time.Hour

const (
	held_check = 30 * time.Minute
	// Refresh runs after every yt-dlp item, so a backfill would otherwise ask SponsorBlock hundreds of times per held episode
	ask_again = 10 * time.Minute
	// Held episodes refresh their answer every held_check, so an older answer belongs to one that is published or deleted
	forget_after = 24 * time.Hour
)

type Config struct {
	DataDir      string
	MediaDir     string
	Ytdlp        string
	Cutter       cut.Cutter
	SponsorBlock sponsorblock.Client
	MaxWait      time.Duration
}

type Fetcher struct {
	store     *store.Store
	data_dir  string
	media_dir string
	ytdlp     string
	cutter    cut.Cutter
	sponsor   sponsorblock.Client
	max_wait  time.Duration
	queue     chan string

	// Held by a fetch, so the check for held episodes never refreshes a feed at the same time
	work sync.Mutex

	mu      sync.Mutex
	pending map[string]bool
	running string
	cancel  context.CancelFunc
	asked   map[string]answer
}

func New(s *store.Store, c Config) *Fetcher {
	return &Fetcher{
		store:     s,
		data_dir:  c.DataDir,
		media_dir: c.MediaDir,
		ytdlp:     c.Ytdlp,
		cutter:    c.Cutter,
		sponsor:   c.SponsorBlock,
		max_wait:  c.MaxWait,
		queue:     make(chan string, 256),
		pending:   map[string]bool{},
		asked:     map[string]answer{},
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
	held := time.NewTicker(held_check)
	defer held.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.updateYtdlp(ctx)
			f.EnqueueAll()
		case <-held.C:
			f.publishWaiting(ctx)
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

// Caller holds f.work, as there is one running slot; DeleteFeed cancels a claimed feed and release then removes its files
func (f *Fetcher) claim(parent context.Context, slug string) (context.Context, store.Feed, func(), bool) {
	ctx, cancel := context.WithTimeout(parent, fetch_timeout)
	f.mu.Lock()
	feed, ok := f.store.Get(slug)
	if !ok {
		f.mu.Unlock()
		cancel()
		return nil, store.Feed{}, nil, false
	}
	f.running = slug
	f.cancel = cancel
	f.mu.Unlock()

	release := func() {
		cancel()
		f.mu.Lock()
		f.running = ""
		f.cancel = nil
		f.mu.Unlock()
		if _, still_there := f.store.Get(slug); !still_there {
			if err := f.removeFiles(slug); err != nil {
				log.Printf("%s: deleting files: %v", slug, err)
			}
		}
	}
	return ctx, feed, release, true
}

func (f *Fetcher) fetchOne(parent context.Context, slug string) {
	f.work.Lock()
	defer f.work.Unlock()

	f.mu.Lock()
	delete(f.pending, slug)
	f.mu.Unlock()

	ctx, feed, release, ok := f.claim(parent, slug)
	if !ok {
		return
	}
	defer release()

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
	options := show.Options{
		Keep:     feed.Keep,
		Remove:   f.remover(ctx, feed.Slug),
		MediaDir: f.media_dir,
		Name:     feed.Name,
		Slug:     feed.Slug,
		Numbered: feed.Numbered,
		Series:   feed.Series,
	}
	if feed.SponsorBlock {
		options.Segments = f.segmentsFor(ctx, feed.Slug)
	}
	return options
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

type answer struct {
	at       time.Time
	segments []cut.Segment
	final    bool
}

// A retry within ask_again, such as after a failed cut, reuses the last answer; the deadline still gets one last ask
func (f *Fetcher) segmentsFor(ctx context.Context, slug string) func(string, time.Time) ([]cut.Segment, bool) {
	return func(id string, published time.Time) ([]cut.Segment, bool) {
		out_of_time := time.Since(published) >= f.max_wait
		f.mu.Lock()
		last := f.asked[id]
		f.mu.Unlock()

		last_chance := out_of_time && len(last.segments) == 0 && !last.final
		if time.Since(last.at) >= ask_again || last_chance {
			segments, err := f.sponsor.Segments(ctx, id)
			if err != nil {
				log.Printf("%s: %s: asking SponsorBlock: %v", slug, id, err)
				segments = last.segments
			}
			last = answer{at: time.Now(), segments: segments, final: out_of_time}
			f.mu.Lock()
			f.asked[id] = last
			for other, old := range f.asked {
				if time.Since(old.at) > forget_after {
					delete(f.asked, other)
				}
			}
			f.mu.Unlock()
		}

		if len(last.segments) == 0 && out_of_time {
			log.Printf("%s: %s: no SponsorBlock segments after %s, publishing uncut", slug, id, f.max_wait)
		}
		return last.segments, len(last.segments) > 0 || out_of_time
	}
}

// A running fetch refreshes its feed after every item, so this round can skip
func (f *Fetcher) publishWaiting(parent context.Context) {
	if !f.work.TryLock() {
		return
	}
	defer f.work.Unlock()
	for _, listed := range f.store.List() {
		if !listed.SponsorBlock {
			continue
		}
		details, err := show.Read(f.FeedDir(listed.Slug))
		if err != nil || details.Waiting == 0 {
			continue
		}
		ctx, feed, release, ok := f.claim(parent, listed.Slug)
		if !ok {
			continue
		}
		refreshed, err := show.Refresh(f.FeedDir(feed.Slug), f.options(ctx, feed))
		release()
		if err != nil {
			log.Printf("%s: publishing held episodes: %v", feed.Slug, err)
			continue
		}
		if refreshed.Waiting < details.Waiting {
			log.Printf("%s: published %d held episodes, %d still waiting for SponsorBlock", feed.Slug, details.Waiting-refreshed.Waiting, refreshed.Waiting)
		}
	}
}
