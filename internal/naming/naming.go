package naming

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var series_pattern = regexp.MustCompile(`^[A-Za-z0-9 ]*$`)

var unsafe_chars = strings.NewReplacer(
	"/", "-", "\\", "-", ":", " -", "*", "", "?", "", "\"", "'", "<", "", ">", "", "|", "-",
)

func ValidSeries(series string) bool {
	return series_pattern.MatchString(series)
}

// Regex for yt-dlp's --match-filters; ValidSeries keeps it free of characters that need escaping
func TitleFilter(series string) string {
	if series == "" {
		return `#[0-9]+`
	}
	return `(?i)` + strings.TrimSpace(series) + ` #[0-9]+`
}

func numberPattern(series string) *regexp.Regexp {
	if strings.TrimSpace(series) == "" {
		return regexp.MustCompile(`#(\d+)`)
	}
	return regexp.MustCompile(`(?i)` + regexp.QuoteMeta(strings.TrimSpace(series)) + ` #(\d+)`)
}

func Number(title string, series string) (int, bool) {
	match := numberPattern(series).FindStringSubmatch(title)
	if match == nil {
		return 0, false
	}
	number, err := strconv.Atoi(match[1])
	return number, err == nil
}

// Drops "| Standup #81" and the variants seen on YouTube: a double space, "-" or ":", or a capital I typed for the bar
func CleanTitle(title string, series string) string {
	pattern := numberPattern(series)
	cleaned := regexp.MustCompile(`\s*(?:[|:\-–—]|\sI)?\s*`+pattern.String()+`\s*(?:[|:\-–—]\s*)?`).ReplaceAllString(title, " ")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.Trim(cleaned, " |:-–—")
	if cleaned == "" {
		return strings.TrimSpace(title)
	}
	return cleaned
}

// Numbered shows: "0081 - Title.m4a"; others: "2026-12-04 - Title.m4a"
func FileName(title string, published time.Time, numbered bool, series string, ext string) string {
	if numbered {
		if number, ok := Number(title, series); ok {
			return Safe(fmt.Sprintf("%04d - %s", number, CleanTitle(title, series))) + ext
		}
	}
	return Safe(published.UTC().Format("2006-01-02")+" - "+title) + ext
}

// Safe for SMB, NFS and Finder: no path separators or reserved characters, and short enough for any filesystem
func Safe(name string) string {
	name = unsafe_chars.Replace(name)
	name = strings.Join(strings.Fields(name), " ")
	name = strings.Trim(name, " .")
	for len(name) > 180 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return strings.TrimRight(name, " .")
}
