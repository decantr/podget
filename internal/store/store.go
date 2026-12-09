package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"podget/internal/atomicfile"
	"podget/internal/naming"
)

type Feed struct {
	Slug         string    `json:"slug"`
	Name         string    `json:"name"`
	Source       string    `json:"source"`
	Keep         int       `json:"keep"`
	SponsorBlock bool      `json:"sponsorblock"`
	Numbered     bool      `json:"numbered"`
	Series       string    `json:"series"`
	Added        time.Time `json:"added"`
	LastRun      time.Time `json:"last_run"`
	LastError    string    `json:"last_error"`
	Complete     bool      `json:"complete"`
}

type Store struct {
	mu    sync.Mutex
	path  string
	feeds []Feed
}

var slug_pattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

var ErrFeedExists = errors.New("a feed with that name already exists")

func Open(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.feeds); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func Validate(f Feed) error {
	if !slug_pattern.MatchString(f.Slug) {
		return errors.New("name needs at least one letter or digit")
	}
	if f.Source == "" {
		return errors.New("source URL is required")
	}
	if !naming.ValidSeries(f.Series) {
		return errors.New("series name can only have letters, digits and spaces")
	}
	if f.Keep < 0 {
		return errors.New("episodes to keep must be 0 (all) or more")
	}
	return nil
}

func (s *Store) List() []Feed {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.feeds)
}

func (s *Store) Get(slug string) (Feed, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(slug)
	if i < 0 {
		return Feed{}, false
	}
	return s.feeds[i], true
}

func (s *Store) Add(f Feed) error {
	if err := Validate(f); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index(f.Slug) >= 0 {
		return ErrFeedExists
	}
	s.feeds = append(s.feeds, f)
	return s.save()
}

func (s *Store) Remove(slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(slug)
	if i < 0 {
		return nil
	}
	s.feeds = slices.Delete(s.feeds, i, i+1)
	return s.save()
}

func (s *Store) SetResult(slug string, run_at time.Time, run_err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(slug)
	if i < 0 {
		return nil
	}
	s.feeds[i].LastRun = run_at
	s.feeds[i].LastError = ""
	if run_err != nil {
		s.feeds[i].LastError = run_err.Error()
	} else {
		s.feeds[i].Complete = true
	}
	return s.save()
}

func (s *Store) index(slug string) int {
	return slices.IndexFunc(s.feeds, func(f Feed) bool { return f.Slug == slug })
}

func (s *Store) save() error {
	data, err := json.MarshalIndent(s.feeds, "", "\t")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, data)
}

func Slugify(name string) string {
	var slug strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			slug.WriteRune(r)
		} else if slug.Len() > 0 && !strings.HasSuffix(slug.String(), "-") {
			slug.WriteByte('-')
		}
	}
	result := slug.String()
	if len(result) > 40 {
		result = result[:40]
	}
	return strings.TrimRight(result, "-")
}
