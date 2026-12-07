package library

import "strings"

// SubtitleTrack describes one subtitle stream reported by ffprobe.
type SubtitleTrack struct {
	StreamIndex int    `json:"stream_index"`
	Language    string `json:"language"`
	Title       string `json:"title,omitempty"`
	Codec       string `json:"codec,omitempty"`
	Forced      bool   `json:"forced,omitempty"`
	Default     bool   `json:"default,omitempty"`
}

// languageAliases maps ISO 639-1, ISO 639-2/B, ISO 639-2/T and English names to one canonical
// ISO 639-2/T code. TMDB reports original_language as ISO 639-1 ("ja"); MKV/MP4 tags use 639-2
// ("jpn", B-form "fre"/"ger"/"chi"); some muxers write names ("Japanese").
var languageAliases = map[string]string{}

func init() {
	for canon, aliases := range map[string][]string{
		"eng": {"en", "english"}, "jpn": {"ja", "japanese"}, "fra": {"fr", "fre", "french"},
		"deu": {"de", "ger", "german"}, "spa": {"es", "spanish", "castellano", "español", "espanol"},
		"ita": {"it", "italian"}, "por": {"pt", "portuguese"}, "rus": {"ru", "russian"},
		"zho": {"zh", "chi", "chinese", "cmn", "mandarin"}, "yue": {"cantonese"},
		"kor": {"ko", "korean"}, "hin": {"hi", "hindi"}, "ara": {"ar", "arabic"},
		"swe": {"sv", "swedish"}, "dan": {"da", "danish"}, "nor": {"no", "nb", "nob", "nn", "nno", "norwegian"},
		"fin": {"fi", "finnish"}, "nld": {"nl", "dut", "dutch"}, "pol": {"pl", "polish"},
		"ces": {"cs", "cze", "czech"}, "hun": {"hu", "hungarian"}, "ell": {"el", "gre", "greek"},
		"tur": {"tr", "turkish"}, "heb": {"he", "iw", "hebrew"}, "tha": {"th", "thai"},
		"vie": {"vi", "vietnamese"}, "ind": {"id", "indonesian"}, "msa": {"ms", "may", "malay"},
		"fas": {"fa", "per", "persian", "farsi"}, "ukr": {"uk", "ukrainian"}, "ron": {"ro", "rum", "romanian"},
		"bul": {"bg", "bulgarian"}, "srp": {"sr", "serbian"}, "hrv": {"hr", "croatian"},
		"isl": {"is", "ice", "icelandic"}, "tam": {"ta", "tamil"}, "tel": {"te", "telugu"},
		"ben": {"bn", "bengali"}, "tgl": {"tl", "fil", "tagalog", "filipino"}, "cat": {"ca", "catalan"},
		"eus": {"eu", "baq", "basque"}, "glg": {"gl", "galician"}, "est": {"et", "estonian"},
		"lav": {"lv", "latvian"}, "lit": {"lt", "lithuanian"}, "slk": {"sk", "slo", "slovak"},
		"slv": {"sl", "slovenian"}, "afr": {"af", "afrikaans"}, "urd": {"ur", "urdu"},
	} {
		languageAliases[canon] = canon
		for _, a := range aliases {
			languageAliases[a] = canon
		}
	}
}

// CanonicalLanguage folds a language tag/name to a canonical ISO 639-2/T code. Unknown values are
// returned lower-cased; empty/"und"/"unk"/"mul"/"zxx" return "" (language not known).
func CanonicalLanguage(s string) string {
	s = strings.ToLower(strings.Trim(strings.TrimSpace(s), " ._-[](){}"))
	switch s {
	case "", "und", "unk", "unknown", "mul", "zxx", "mis":
		return ""
	}
	if c, ok := languageAliases[s]; ok {
		return c
	}
	if i := strings.IndexAny(s, "-_"); i > 0 { // "en-US", "pt_BR"
		if c, ok := languageAliases[s[:i]]; ok {
			return c
		}
	}
	return s
}

// Reasons returned by SelectOriginalLanguageTracks.
const (
	ReasonNoOriginalAudio        = "no_original_audio"
	ReasonNoEnglishSubtitleOrDub = "no_english_subtitle_or_dub"
)

// SelectOriginalLanguageTracks applies the original-language policy (operator 2026-12-07):
//   - the original-language audio must be present (a release that only has dubs is rejected);
//   - when the original language is not English, the release must also carry English subtitles or
//     an English audio track.
//
// Returns the audio track to play (the original-language main track) and, for non-English
// originals, the English subtitle to show (nil when only an English dub satisfies the rule).
// Releases whose audio carries no language tags at all cannot be judged a dub; their first main
// track is accepted as the original.
func SelectOriginalLanguageTracks(audio []AudioTrack, subs []SubtitleTrack, originalLanguage string) (AudioTrack, *SubtitleTrack, string) {
	orig := CanonicalLanguage(originalLanguage)
	var original *AudioTrack
	var english *AudioTrack
	var firstMain *AudioTrack
	allUntagged := true
	for i := range audio {
		t := audio[i]
		if isCommentaryOrDescriptive(t) {
			continue
		}
		if firstMain == nil {
			firstMain = &audio[i]
		}
		lang := CanonicalLanguage(t.Language)
		if lang != "" {
			allUntagged = false
		}
		if lang == orig && original == nil {
			original = &audio[i]
		}
		if lang == "eng" && english == nil {
			english = &audio[i]
		}
	}
	if original == nil && allUntagged && firstMain != nil {
		original = firstMain
	}
	if original == nil {
		return AudioTrack{}, nil, ReasonNoOriginalAudio
	}
	if orig == "eng" || orig == "" {
		return *original, nil, ""
	}
	var englishSub *SubtitleTrack
	for i := range subs {
		if CanonicalLanguage(subs[i].Language) != "eng" {
			continue
		}
		// Prefer full subtitles over forced-only (signs/songs) tracks.
		if englishSub == nil || (englishSub.Forced && !subs[i].Forced) {
			englishSub = &subs[i]
		}
	}
	if englishSub == nil && english == nil {
		return AudioTrack{}, nil, ReasonNoEnglishSubtitleOrDub
	}
	return *original, englishSub, ""
}
