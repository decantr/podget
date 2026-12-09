package cut

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMergeJoinsOverlapsAndStretchesToEnds(t *testing.T) {
	got := Merge([]Segment{
		{Start: 870.3, End: 890},
		{Start: 162.3, End: 265.4},
		{Start: 856.5, End: 871.1},
		{Start: 0.1, End: 5},
		{Start: 300, End: 299},
	}, 889.8)

	want := []Segment{{Start: 0, End: 5}, {Start: 162.3, End: 265.4}, {Start: 856.5, End: 889.8}}
	if !slices.Equal(got, want) {
		t.Errorf("Merge = %v, want %v", got, want)
	}
}

func TestKeep(t *testing.T) {
	got := Keep([]Segment{{Start: 0, End: 5}, {Start: 162.3, End: 265.4}, {Start: 856.5, End: 889.8}}, 889.8)

	want := []Segment{{Start: 5, End: 162.3}, {Start: 265.4, End: 856.5}}
	if !slices.Equal(got, want) {
		t.Errorf("Keep = %v, want %v", got, want)
	}
}

func TestFilterFadesOnlyAtCuts(t *testing.T) {
	got := Filter([]Segment{{Start: 0, End: 10}, {Start: 20, End: 30}}, 30)

	want := "[0:a]atrim=start=0.000:end=10.000,asetpts=PTS-STARTPTS,afade=t=out:st=9.985:d=0.015[p0];" +
		"[0:a]atrim=start=20.000:end=30.000,asetpts=PTS-STARTPTS,afade=t=in:d=0.015[p1];" +
		"[p0][p1]concat=n=2:v=0:a=1[out]"
	if got != want {
		t.Errorf("Filter =\n%s\nwant\n%s", got, want)
	}
}

func TestParseLevels(t *testing.T) {
	output := "frame:0    pts:0       pts_time:0\nlavfi.astats.Overall.RMS_level=-30.5\nframe:1    pts:441     pts_time:0.01\nlavfi.astats.Overall.RMS_level=-inf\n"

	got := parseLevels([]byte(output))

	want := []level{{at: 0, level: -30.5}, {at: 0.01, level: -200}}
	if !slices.Equal(got, want) {
		t.Errorf("parseLevels = %v, want %v", got, want)
	}
}

// Speech, a short pause, then a loud sponsor sting that starts 0.3 s before SponsorBlock says it does
func TestRemoveSnapsToTheQuietBeforeALateSegment(t *testing.T) {
	ffmpeg, ffprobe := tools(t)
	path := filepath.Join(t.TempDir(), "episode.m4a")
	source := "sine=frequency=300:duration=5,volume=0.05[a];anullsrc=r=44100:cl=mono,atrim=duration=0.4[gap];" +
		"sine=frequency=900:duration=3,volume=0.9[sting];[a][gap][sting]concat=n=3:v=0:a=1"
	if output, err := exec.Command(ffmpeg, "-v", "error", "-filter_complex", source, "-c:a", "aac", "-b:a", "128k", path).CombinedOutput(); err != nil {
		t.Fatalf("making test audio: %v: %s", err, output)
	}
	cutter := Cutter{FFmpeg: ffmpeg, FFprobe: ffprobe}

	duration, did_cut, err := cutter.Remove(context.Background(), path, []Segment{{Start: 5.7, End: 8.4}}, 8.4)

	if err != nil || !did_cut {
		t.Fatalf("Remove = %v, %v", did_cut, err)
	}
	if duration < 5.0 || duration > 5.45 {
		t.Errorf("duration = %.2f, want the sting gone and the cut inside the 5.0 to 5.4 s pause", duration)
	}
	peak := peakLevel(t, ffmpeg, path, duration-0.2)
	if peak > -20 {
		t.Errorf("last 0.2 s peaks at %.1f dB, want no sting", peak)
	}
}

func TestRemoveSkipsAnAlreadyCutFile(t *testing.T) {
	ffmpeg, ffprobe := tools(t)
	path := filepath.Join(t.TempDir(), "episode.m4a")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=duration=3", "-c:a", "aac", path).CombinedOutput(); err != nil {
		t.Fatalf("making test audio: %v: %s", err, output)
	}

	duration, did_cut, err := Cutter{FFmpeg: ffmpeg, FFprobe: ffprobe}.Remove(context.Background(), path, []Segment{{Start: 1, End: 2}}, 10)

	if err != nil || did_cut || math.Abs(duration-3) > 0.1 {
		t.Errorf("Remove = %.2f, %v, %v, want the 3 s file left alone", duration, did_cut, err)
	}
}

func tools(t *testing.T) (string, string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	return ffmpeg, ffprobe
}

func peakLevel(t *testing.T, ffmpeg string, path string, from float64) float64 {
	t.Helper()
	output, err := exec.Command(ffmpeg, "-v", "info", "-ss", strconv.FormatFloat(from, 'f', 3, 64), "-i", path,
		"-af", "astats=measure_overall=Peak_level:measure_perchannel=none", "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("measuring: %v: %s", err, output)
	}
	for _, line := range strings.Split(string(output), "\n") {
		if _, value, ok := strings.Cut(line, "Peak level dB: "); ok {
			if db, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
				return db
			}
		}
	}
	return math.Inf(-1)
}
