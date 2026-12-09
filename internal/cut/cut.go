package cut

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Segment struct {
	Category string  `json:"category,omitempty"`
	Start    float64 `json:"start_time"`
	End      float64 `json:"end_time"`
}

const (
	// SponsorBlock times are crowd-sourced and often a fraction of a second off
	snap_window = 0.6
	fade        = 0.015
	edge        = 0.3
)

type Cutter struct {
	FFmpeg  string
	FFprobe string
}

// Returns the length afterwards and whether it cut; a file already shorter than the uncut length, e.g. cut by an older run, is left alone
func (c Cutter) Remove(ctx context.Context, path string, segments []Segment, uncut_duration float64) (float64, bool, error) {
	duration, err := c.duration(ctx, path)
	if err != nil {
		return 0, false, err
	}
	if uncut_duration > 0 && duration < uncut_duration-1 {
		return duration, false, nil
	}
	removed := Merge(segments, duration)
	if len(removed) == 0 {
		return duration, false, nil
	}
	for i, segment := range removed {
		if segment.Start > 0 {
			removed[i].Start = c.quietest(ctx, path, segment.Start-snap_window, segment.Start+0.1, true, segment.Start)
		}
		if segment.End < duration {
			removed[i].End = c.quietest(ctx, path, segment.End-0.1, segment.End+snap_window, false, segment.End)
		}
	}
	parts := Keep(removed, duration)
	if len(parts) == 0 {
		return duration, false, fmt.Errorf("cuts would remove the whole episode")
	}
	if err := c.write(ctx, path, parts, duration); err != nil {
		return duration, false, err
	}
	after, err := c.duration(ctx, path)
	return after, true, err
}

// Merges overlapping segments, and stretches ones near either end to that end so no sliver is left
func Merge(segments []Segment, duration float64) []Segment {
	sorted := slices.Clone(segments)
	slices.SortFunc(sorted, func(a, b Segment) int { return cmp.Compare(a.Start, b.Start) })
	var merged []Segment
	for _, s := range sorted {
		s.Start = max(s.Start, 0)
		s.End = min(s.End, duration)
		if s.End <= s.Start {
			continue
		}
		if s.Start < edge {
			s.Start = 0
		}
		if s.End > duration-edge {
			s.End = duration
		}
		if n := len(merged); n > 0 && s.Start <= merged[n-1].End {
			merged[n-1].End = max(merged[n-1].End, s.End)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

func Keep(removed []Segment, duration float64) []Segment {
	var parts []Segment
	at := 0.0
	for _, r := range removed {
		if r.Start > at {
			parts = append(parts, Segment{Start: at, End: r.Start})
		}
		at = max(at, r.End)
	}
	if at < duration {
		parts = append(parts, Segment{Start: at, End: duration})
	}
	return parts
}

func Filter(parts []Segment, duration float64) string {
	var filter strings.Builder
	for i, p := range parts {
		length := p.End - p.Start
		fmt.Fprintf(&filter, "[0:a]atrim=start=%.3f:end=%.3f,asetpts=PTS-STARTPTS", p.Start, p.End)
		if p.Start > 0 {
			fmt.Fprintf(&filter, ",afade=t=in:d=%.3f", fade)
		}
		if p.End < duration {
			fmt.Fprintf(&filter, ",afade=t=out:st=%.3f:d=%.3f", max(length-fade, 0), fade)
		}
		fmt.Fprintf(&filter, "[p%d];", i)
	}
	for i := range parts {
		fmt.Fprintf(&filter, "[p%d]", i)
	}
	fmt.Fprintf(&filter, "concat=n=%d:v=0:a=1[out]", len(parts))
	return filter.String()
}

func (c Cutter) write(ctx context.Context, path string, parts []Segment, duration float64) error {
	tmp := filepath.Join(filepath.Dir(path), ".cut-"+filepath.Base(path))
	cmd := exec.CommandContext(ctx, c.FFmpeg, "-v", "error", "-y", "-i", path,
		"-filter_complex", Filter(parts, duration), "-map", "[out]",
		"-map_metadata", "0", "-map_chapters", "-1",
		"-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", "-f", "mp4", tmp)
	if output, err := cmd.CombinedOutput(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("ffmpeg cut: %v: %s", err, bytes.TrimSpace(output))
	}
	return os.Rename(tmp, path)
}

func (c Cutter) duration(ctx context.Context, path string) (float64, error) {
	output, err := exec.CommandContext(ctx, c.FFprobe, "-v", "error",
		"-show_entries", "format=duration", "-of", "csv=p=0", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	return strconv.ParseFloat(strings.TrimSpace(string(output)), 64)
}

// Finds the quietest 10 ms in the window; ties go to the end that keeps more of the episode
func (c Cutter) quietest(ctx context.Context, path string, from float64, to float64, prefer_late bool, fallback float64) float64 {
	from = max(from, 0)
	cmd := exec.CommandContext(ctx, c.FFmpeg, "-v", "error",
		"-ss", strconv.FormatFloat(from, 'f', 3, 64), "-t", strconv.FormatFloat(to-from, 'f', 3, 64), "-i", path,
		"-af", "asetnsamples=n=441,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=-",
		"-f", "null", "-")
	output, err := cmd.Output()
	if err != nil {
		return fallback
	}
	levels := parseLevels(output)
	if len(levels) == 0 {
		return fallback
	}
	best := levels[0]
	for _, l := range levels[1:] {
		if l.level < best.level || (prefer_late && l.level == best.level) {
			best = l
		}
	}
	return from + best.at
}

type level struct {
	at    float64
	level float64
}

func parseLevels(output []byte) []level {
	var levels []level
	at := 0.0
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := scanner.Text()
		if i := strings.Index(line, "pts_time:"); i >= 0 {
			at, _ = strconv.ParseFloat(strings.Fields(line[i+len("pts_time:"):])[0], 64)
			continue
		}
		if value, ok := strings.CutPrefix(line, "lavfi.astats.Overall.RMS_level="); ok {
			db, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsInf(db, -1) {
				db = -200
			}
			levels = append(levels, level{at: at, level: db})
		}
	}
	return levels
}
