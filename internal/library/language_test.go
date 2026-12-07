package library

import "testing"

func a(idx int, lang, title string) AudioTrack {
	return AudioTrack{StreamIndex: idx, Language: lang, Title: title}
}
func s(idx int, lang string, forced bool) SubtitleTrack {
	return SubtitleTrack{StreamIndex: idx, Language: lang, Forced: forced}
}

func TestCanonicalLanguage(t *testing.T) {
	for in, want := range map[string]string{"ja": "jpn", "JPN": "jpn", "Japanese": "jpn", "fre": "fra", "fr": "fra",
		"ger": "deu", "chi": "zho", "en-US": "eng", "eng": "eng", "und": "", "": "", "pt_BR": "por", "xx": "xx"} {
		if got := CanonicalLanguage(in); got != want {
			t.Errorf("CanonicalLanguage(%q)=%q want %q", in, got, want)
		}
	}
}

func TestOriginalLanguagePolicy(t *testing.T) {
	cases := []struct {
		name     string
		audio    []AudioTrack
		subs     []SubtitleTrack
		orig     string
		reason   string
		audioIdx int
		subIdx   int // -1 = none
	}{
		{"japanese film, jpn audio + eng subs", []AudioTrack{a(1, "jpn", "")}, []SubtitleTrack{s(2, "eng", false)}, "ja", "", 1, 2},
		{"japanese film, english dub only is rejected", []AudioTrack{a(1, "eng", "")}, []SubtitleTrack{s(2, "eng", false)}, "ja", ReasonNoOriginalAudio, 0, -1},
		{"japanese film, russian voice-over + jpn, no english", []AudioTrack{a(1, "rus", "MVO"), a(2, "jpn", "")}, []SubtitleTrack{s(3, "rus", false)}, "ja", ReasonNoEnglishSubtitleOrDub, 0, -1},
		{"japanese film, jpn + english dub track, no subs", []AudioTrack{a(1, "eng", ""), a(2, "jpn", "")}, nil, "ja", "", 2, -1},
		{"forced english subs lose to full english subs", []AudioTrack{a(1, "jpn", "")}, []SubtitleTrack{s(2, "eng", true), s(3, "eng", false)}, "ja", "", 1, 3},
		{"english original needs only english audio", []AudioTrack{a(1, "eng", "")}, nil, "en", "", 1, -1},
		{"english original dubbed to spanish is rejected", []AudioTrack{a(1, "spa", "")}, nil, "en", ReasonNoOriginalAudio, 0, -1},
		{"untagged single track cannot be judged a dub", []AudioTrack{a(1, "und", "")}, []SubtitleTrack{s(2, "eng", false)}, "ja", "", 1, 2},
		{"commentary in the original language does not count", []AudioTrack{a(1, "spa", ""), a(2, "eng", "Director's Commentary")}, nil, "en", ReasonNoOriginalAudio, 0, -1},
	}
	for _, c := range cases {
		got, sub, reason := SelectOriginalLanguageTracks(c.audio, c.subs, c.orig)
		if reason != c.reason {
			t.Errorf("%s: reason %q want %q", c.name, reason, c.reason)
			continue
		}
		if reason != "" {
			continue
		}
		if got.StreamIndex != c.audioIdx {
			t.Errorf("%s: audio %d want %d", c.name, got.StreamIndex, c.audioIdx)
		}
		if (sub == nil) != (c.subIdx < 0) || (sub != nil && sub.StreamIndex != c.subIdx) {
			t.Errorf("%s: subtitle %+v want index %d", c.name, sub, c.subIdx)
		}
	}
}
