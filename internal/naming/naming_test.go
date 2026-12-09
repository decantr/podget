package naming

import (
	"strings"
	"testing"
	"time"
)

func TestNumberAndCleanTitleOnRealStandupTitles(t *testing.T) {
	for title, want := range map[string]string{
		"ThePrimeagen is Building a Homelab | Standup #81":         "0081 - ThePrimeagen is Building a Homelab.m4a",
		"Don't Clean Code! with Creator of HTMX |  Standup #9":     "0009 - Don't Clean Code! with Creator of HTMX.m4a",
		"Amazon fires middle management I Standup #2":              "0002 - Amazon fires middle management.m4a",
		"Why software keeps breaking (Lost Episode) | Standup #74": "0074 - Why software keeps breaking (Lost Episode).m4a",
		"Standup #12: Rust in the Kernel":                          "0012 - Rust in the Kernel.m4a",
	} {
		if got := FileName(title, time.Time{}, true, "Standup", ".m4a"); got != want {
			t.Errorf("FileName(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestNumberRespectsSeries(t *testing.T) {
	if _, ok := Number("Casey Buys Pokémon Cards | Parking Lot #3", "Standup"); ok {
		t.Error("a Parking Lot title matched the Standup series")
	}
	if n, ok := Number("Living like Trash | Parking Lot #2", "parking lot"); !ok || n != 2 {
		t.Errorf("Number = %d, %v, want 2 with a case-insensitive series", n, ok)
	}
	if n, ok := Number("Episode about things #417", ""); !ok || n != 417 {
		t.Errorf("Number = %d, %v, want 417 with no series", n, ok)
	}
}

func TestFileNameUsesDateWhenNotNumbered(t *testing.T) {
	published := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)

	got := FileName("What Actually Is The Secret Fire?", published, false, "", ".m4a")

	if got != "2026-12-04 - What Actually Is The Secret Fire.m4a" {
		t.Errorf("FileName = %q", got)
	}
}

func TestFileNameFallsBackToDateWithoutANumber(t *testing.T) {
	published := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

	got := FileName("Bonus: live Q&A", published, true, "Standup", ".m4a")

	if got != "2026-01-02 - Bonus - live Q&A.m4a" {
		t.Errorf("FileName = %q", got)
	}
}

func TestSafe(t *testing.T) {
	for name, want := range map[string]string{
		"AC/DC: Live?":          "AC-DC - Live",
		`Say "hi" <now> | here`: "Say 'hi' now - here",
		"  dots...  ":           "dots",
	} {
		if got := Safe(name); got != want {
			t.Errorf("Safe(%q) = %q, want %q", name, got, want)
		}
	}
	if got := Safe(strings.Repeat("é", 200)); len(got) > 180 || !strings.HasPrefix(got, "é") || strings.ContainsRune(got, '�') {
		t.Errorf("Safe cut a long name to %d bytes or split a character", len(got))
	}
}

func TestValidSeries(t *testing.T) {
	if !ValidSeries("Parking Lot") || ValidSeries("Standup'; rm") {
		t.Error("ValidSeries allows only letters, digits and spaces")
	}
}
