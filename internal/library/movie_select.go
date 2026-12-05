package library

import (
	"path"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// FeatureMinBytes is the smallest video file counted as a feature-length film when deciding
// whether a torrent holds more than one movie (samples, extras and trailers are below it).
const FeatureMinBytes int64 = 300 * 1024 * 1024

// normalizeTitle lowercases, strips diacritics and collapses every non-alphanumeric run to a
// single space: "Yôjinbô (1961)" -> "yojinbo 1961", "Indiana.Jones.and.the" -> "indiana jones and the".
func normalizeTitle(s string) string {
	var b strings.Builder
	space := true
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case r == '&':
			if !space {
				b.WriteByte(' ')
			}
			b.WriteString("and ")
			space = true
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		default:
			if !space {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// movieMatchText is the part of a torrent file path that names the film: everything below the
// torrent's top-level folder (a pack's root name, e.g. "IMDB TOP 101-150", names no single film).
func movieMatchText(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if i := strings.Index(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return " " + normalizeTitle(strings.TrimSuffix(p, path.Ext(p))) + " "
}

// MovieFileMatches reports whether a file path names the requested film: the normalized title
// appears as whole words, and when the path carries the requested year that year is present.
// An empty title matches everything (no information to check against).
func MovieFileMatches(p, title string, year int) (titleOK, yearOK bool) {
	t := normalizeTitle(title)
	if t == "" {
		return true, true
	}
	text := movieMatchText(p)
	titleOK = strings.Contains(text, " "+t+" ")
	if !titleOK && strings.HasPrefix(t, "the ") {
		titleOK = strings.Contains(text, " "+strings.TrimPrefix(t, "the ")+" ")
	}
	yearOK = year <= 0 || strings.Contains(text, " "+strconv.Itoa(year)+" ")
	return titleOK, yearOK
}

// IsMultiFeature reports whether a torrent carries more than one feature-length video file
// (a collection / pack), in which case the requested film must be identified by name.
func IsMultiFeature(files []FileStat) bool {
	n := 0
	for _, f := range files {
		if IsVideoFile(f.Path) && f.Length >= FeatureMinBytes {
			n++
		}
	}
	return n > 1
}

// SelectMovieFile picks the requested film's file. A single-film torrent keeps the historic
// rule (largest video in the size band). A pack must name the film: the largest in-band file
// whose path matches the title (preferring one that also carries the year); none ->
// "target_movie_not_found" rather than streaming whichever film happens to be biggest
// (Yojimbo 2026-12: a 50-film pack served Indiana Jones and the Last Crusade).
func SelectMovieFile(files []FileStat, title string, year int, is4K bool) (FileStat, string) {
	videos := FilterVideoFiles(files, is4K)
	if len(videos) == 0 {
		return FileStat{}, "no_valid_files"
	}
	if !IsMultiFeature(files) {
		return largest(videos), ""
	}
	var withYear, titleOnly []FileStat
	for _, f := range videos {
		tOK, yOK := MovieFileMatches(f.Path, title, year)
		switch {
		case tOK && yOK:
			withYear = append(withYear, f)
		case tOK && !hasYear(f.Path):
			// No year in the path at all: accept on title. A title with a DIFFERENT year is a
			// remake/namesake and is never accepted.
			titleOnly = append(titleOnly, f)
		}
	}
	if len(withYear) > 0 {
		return largest(withYear), ""
	}
	if len(titleOnly) > 0 {
		return largest(titleOnly), ""
	}
	return FileStat{}, "target_movie_not_found"
}

func hasYear(p string) bool {
	for _, w := range strings.Fields(movieMatchText(p)) {
		if len(w) == 4 && (strings.HasPrefix(w, "19") || strings.HasPrefix(w, "20")) {
			if _, err := strconv.Atoi(w); err == nil {
				return true
			}
		}
	}
	return false
}

func largest(fs []FileStat) FileStat {
	best := fs[0]
	for _, f := range fs[1:] {
		if f.Length > best.Length {
			best = f
		}
	}
	return best
}
