package show

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"podget/internal/atomicfile"
	"podget/internal/cut"
	"podget/internal/naming"
)

type Show struct {
	Title       string    `json:"title"`
	Folder      string    `json:"folder"`
	Description string    `json:"description"`
	Link        string    `json:"link"`
	Image       string    `json:"image"`
	Episodes    []Episode `json:"episodes"`
	Waiting     int       `json:"waiting"`
}

type Episode struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Link        string    `json:"link"`
	Image       string    `json:"image"`
	Published   time.Time `json:"published"`
	Duration    int       `json:"duration"`
	Number      int       `json:"number,omitempty"`
	File        string    `json:"file"`
	Size        int64     `json:"size"`
}

type thumbnail struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Width int    `json:"width"`
}

type playlistInfo struct {
	Title       string      `json:"title"`
	Channel     string      `json:"channel"`
	Uploader    string      `json:"uploader"`
	Description string      `json:"description"`
	WebpageURL  string      `json:"webpage_url"`
	Thumbnails  []thumbnail `json:"thumbnails"`
}

type videoInfo struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	WebpageURL  string  `json:"webpage_url"`
	Thumbnail   string  `json:"thumbnail"`
	Timestamp   int64   `json:"timestamp"`
	UploadDate  string  `json:"upload_date"`
	Duration    float64 `json:"duration"`

	SponsorBlock []cut.Segment `json:"sponsorblock_chapters,omitempty"`
	Cut          bool          `json:"podget_cut,omitempty"`
	Length       float64       `json:"podget_length,omitempty"`
	File         string        `json:"podget_file,omitempty"`
}

const ChannelInfo = "channel"

// Returns the audio's length afterwards, which differs from yt-dlp's duration once segments are cut
type Remover func(path string, segments []cut.Segment, uncut_duration float64) (float64, error)

type Options struct {
	Keep     int
	Remove   Remover
	MediaDir string
	Name     string
	Slug     string
	Numbered bool
	Series   string
	// Nil publishes at once; otherwise an episode is held until it returns ready, then cut with the segments it returns
	Segments func(id string, published time.Time) (segments []cut.Segment, ready bool)
}

type episodeState int

const (
	not_ready episodeState = iota
	waiting
	listed
)

const (
	show_file     = "show.json"
	playlist_info = ChannelInfo + ".info.json"
	MediaExt      = ".m4a"
	MediaType     = "audio/mp4"
	compact_limit = 64 * 1024
)

// Keep 0 keeps every episode
func Refresh(dir string, o Options) (Show, error) {
	show := readPlaylistInfo(filepath.Join(dir, playlist_info))
	show.Folder = naming.Safe(Title(o.Name, show.Title, o.Slug))

	info_files, err := filepath.Glob(filepath.Join(dir, "*.info.json"))
	if err != nil {
		return show, err
	}
	for _, path := range info_files {
		if filepath.Base(path) == playlist_info {
			continue
		}
		episode, state := readEpisode(dir, path, o, show.Folder)
		switch state {
		case listed:
			show.Episodes = append(show.Episodes, episode)
		case waiting:
			show.Waiting++
		}
	}

	slices.SortFunc(show.Episodes, func(a, b Episode) int {
		return b.Published.Compare(a.Published)
	})
	if o.Keep > 0 && len(show.Episodes) > o.Keep {
		for _, old := range show.Episodes[o.Keep:] {
			os.Remove(filepath.Join(o.MediaDir, old.File))
			os.Remove(filepath.Join(dir, old.ID+".info.json"))
		}
		show.Episodes = show.Episodes[:o.Keep]
	}

	data, err := json.MarshalIndent(show, "", "\t")
	if err != nil {
		return show, err
	}
	return show, atomicfile.Write(filepath.Join(dir, show_file), data)
}

func Read(dir string) (Show, error) {
	var show Show
	data, err := os.ReadFile(filepath.Join(dir, show_file))
	if errors.Is(err, os.ErrNotExist) {
		return show, nil
	}
	if err != nil {
		return show, err
	}
	return show, json.Unmarshal(data, &show)
}

func readPlaylistInfo(path string) Show {
	var info playlistInfo
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &info) != nil {
		return Show{}
	}
	title := info.Channel
	if title == "" {
		title = info.Uploader
	}
	if title == "" {
		title = info.Title
	}
	return Show{
		Title:       title,
		Description: info.Description,
		Link:        info.WebpageURL,
		Image:       pickCover(info.Thumbnails),
	}
}

// Apple Podcasts wants square art, so the channel avatar beats the wide banner
func pickCover(thumbnails []thumbnail) string {
	for _, t := range thumbnails {
		if t.ID == "avatar_uncropped" {
			return t.URL
		}
	}
	best := ""
	best_width := -1
	for _, t := range thumbnails {
		if t.Width > best_width && !strings.Contains(t.ID, "banner") {
			best = t.URL
			best_width = t.Width
		}
	}
	return best
}

// An episode counts only once its audio is complete, so half-downloaded files stay out of the feed
func readEpisode(dir string, info_path string, o Options, folder string) (Episode, episodeState) {
	var info videoInfo
	data, err := os.ReadFile(info_path)
	if err != nil || json.Unmarshal(data, &info) != nil || info.ID == "" {
		return Episode{}, not_ready
	}
	path := filepath.Join(dir, info.ID+MediaExt)
	if info.File != "" {
		path = filepath.Join(o.MediaDir, info.File)
	}
	stat, err := os.Stat(path)
	if err != nil {
		return Episode{}, not_ready
	}
	published := publishedAt(info, stat.ModTime())

	if info.File == "" && !info.Cut && o.Segments != nil {
		segments, ready := o.Segments(info.ID, published)
		if !ready {
			if len(data) > compact_limit {
				compactInfo(info_path, info)
			}
			return Episode{}, waiting
		}
		info.SponsorBlock = segments
	}

	changed := false
	if len(info.SponsorBlock) > 0 && !info.Cut && o.Remove != nil {
		length, err := o.Remove(path, info.SponsorBlock, info.Duration)
		if err != nil {
			log.Printf("%s: %s: cutting SponsorBlock segments, will retry: %v", o.Slug, info.ID, err)
			return Episode{}, not_ready
		}
		info.Length = length
		info.Cut = true
		changed = true
	}
	if info.File == "" {
		file, err := moveToMedia(path, o, folder, info.ID, naming.FileName(info.Title, published, o.Numbered, o.Series, MediaExt))
		if err != nil {
			log.Printf("%s: %s: moving to %s, will retry: %v", o.Slug, info.ID, o.MediaDir, err)
			compactInfo(info_path, info)
			return Episode{}, not_ready
		}
		info.File = file
		path = filepath.Join(o.MediaDir, file)
		changed = true
	}
	if changed || len(data) > compact_limit {
		compactInfo(info_path, info)
	}
	if stat, err = os.Stat(path); err != nil {
		return Episode{}, not_ready
	}

	episode := Episode{
		ID:          info.ID,
		Title:       info.Title,
		Description: info.Description,
		Link:        info.WebpageURL,
		Image:       info.Thumbnail,
		Published:   published,
		Duration:    int(math.Round(episodeLength(info))),
		File:        info.File,
		Size:        stat.Size(),
	}
	if o.Numbered {
		episode.Number, _ = naming.Number(info.Title, o.Series)
	}
	return episode, listed
}

// Returns the path relative to the media folder; a name already taken by another episode gets the video ID added
func moveToMedia(from string, o Options, folder string, id string, name string) (string, error) {
	if err := os.MkdirAll(filepath.Join(o.MediaDir, folder), 0o755); err != nil {
		return "", err
	}
	file := filepath.Join(folder, name)
	if _, err := os.Stat(filepath.Join(o.MediaDir, file)); err == nil {
		ext := filepath.Ext(name)
		file = filepath.Join(folder, strings.TrimSuffix(name, ext)+" ("+id+")"+ext)
	}
	return file, moveFile(from, filepath.Join(o.MediaDir, file))
}

// The media folder can be on another filesystem, such as a network share, where rename fails, so it falls back to copying
func moveFile(from string, to string) error {
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	part := to + ".part"
	target, err := os.Create(part)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		target.Close()
		os.Remove(part)
		return err
	}
	if err := target.Close(); err != nil {
		os.Remove(part)
		return err
	}
	if err := os.Rename(part, to); err != nil {
		os.Remove(part)
		return err
	}
	return os.Remove(from)
}

// A feed's own name wins over the channel's, so a show can be renamed
func Title(name string, channel string, slug string) string {
	return firstNonEmpty(name, channel, slug)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// yt-dlp's info files are mostly caption links and stream formats, about 4 MB each; podget needs about 1 KB of them
func compactInfo(info_path string, info videoInfo) {
	data, err := json.Marshal(info)
	if err != nil {
		return
	}
	if err := atomicfile.Write(info_path, data); err != nil {
		log.Printf("compacting %s: %v", info_path, err)
	}
}

func episodeLength(info videoInfo) float64 {
	if info.Length > 0 {
		return info.Length
	}
	return info.Duration
}

func publishedAt(info videoInfo, fallback time.Time) time.Time {
	if info.Timestamp > 0 {
		return time.Unix(info.Timestamp, 0).UTC()
	}
	if day, err := time.Parse("20060102", info.UploadDate); err == nil {
		return day
	}
	return fallback.UTC()
}
