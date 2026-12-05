package library

import "testing"

const gb = int64(1 << 30)

// The real 2026-12 Yojimbo pack: 50 films, the largest was Indiana Jones and the Last Crusade.
func yojimboPack(withYojimbo bool) []FileStat {
	root := "【更多蓝光电影访问 www.BBQDDQ.com】IMDB电影合集.TOP101-150.简繁英字幕.大部分国语音轨/"
	fs := []FileStat{
		{ID: 1, Path: root + "114.夺宝奇兵3.Indiana.Jones.and.the.Last.Crusade.1989.BluRay.1080p.x265.10bit.2Audio.MNHD-FRDS/Indiana.Jones.and.the.Last.Crusade.1989.BluRay.1080p.x265.10bit.2Audio.MNHD-FRDS.mkv", Length: 9 * gb},
		{ID: 2, Path: root + "120.Heat.1995.BluRay.1080p.x265.10bit.MNHD-FRDS/Heat.1995.BluRay.1080p.x265.10bit.MNHD-FRDS.mkv", Length: 8 * gb},
		{ID: 3, Path: root + "readme.txt", Length: 100},
	}
	if withYojimbo {
		fs = append(fs, FileStat{ID: 4, Path: root + "131.用心棒.Yojimbo.1961.BluRay.1080p.x265.10bit.MNHD-FRDS/Yojimbo.1961.BluRay.1080p.x265.10bit.MNHD-FRDS.mkv", Length: 3 * gb})
	}
	return fs
}

func TestSelectMovieFile_PackWithoutTheFilmIsRejected(t *testing.T) {
	if f, r := SelectMovieFile(yojimboPack(false), "Yojimbo", 1961, false); r != "target_movie_not_found" {
		t.Fatalf("pack without Yojimbo must be rejected, got %q (%s)", r, f.Path)
	}
}

func TestSelectMovieFile_PackPicksTheNamedFilmNotTheLargest(t *testing.T) {
	f, r := SelectMovieFile(yojimboPack(true), "Yojimbo", 1961, false)
	if r != "" || f.ID != 4 {
		t.Fatalf("want Yojimbo (id 4), got id %d reason %q", f.ID, r)
	}
}

func TestSelectMovieFile_PackRejectsSameTitleDifferentYear(t *testing.T) {
	fs := []FileStat{
		{Path: "Collection/Scarface.1983.1080p.mkv", Length: 8 * gb},
		{Path: "Collection/Other.Film.2001.1080p.mkv", Length: 8 * gb},
	}
	if _, r := SelectMovieFile(fs, "Scarface", 1932, false); r != "target_movie_not_found" {
		t.Fatalf("a remake with another year must not be accepted, got %q", r)
	}
	fs[0].Path = "Collection/Scarface/Scarface.1080p.mkv"
	if f, r := SelectMovieFile(fs, "Scarface", 1932, false); r != "" || f.Path != fs[0].Path {
		t.Fatalf("a title match with no year in the path is accepted, got %q %q", f.Path, r)
	}
}

func TestSelectMovieFile_SingleFilmTorrentNeedsNoNameMatch(t *testing.T) {
	// Foreign-titled single-film torrents (e.g. Russian "Телохранитель") keep working.
	fs := []FileStat{
		{Path: "Телохранитель [1961 BDRip 1080p]/Телохранитель.mkv", Length: 12 * gb},
		{Path: "Телохранитель [1961 BDRip 1080p]/sample.mkv", Length: 50 << 20},
	}
	if f, r := SelectMovieFile(fs, "Yojimbo", 1961, false); r != "" || f.Length != 12*gb {
		t.Fatalf("single-film torrent must select its film, got %q %q", f.Path, r)
	}
}

func TestSelectMovieFile_Normal1080pEncodeIsAccepted(t *testing.T) {
	// YTS-size 1080p (~2 GB) used to fail the 4 GB floor with no_valid_files.
	fs := []FileStat{{Path: "Yojimbo (1961) [1080p] [BluRay] [YTS.MX]/Yojimbo.1961.1080p.BluRay.x264-[YTS.MX].mp4", Length: 2 * gb}}
	if _, r := SelectMovieFile(fs, "Yojimbo", 1961, false); r != "" {
		t.Fatalf("a 2 GB 1080p encode must be accepted, got %q", r)
	}
}

func TestMovieFileMatches_Normalisation(t *testing.T) {
	cases := []struct {
		path, title string
		year        int
		want        bool
	}{
		{"x/Yôjinbô.1961.mkv", "Yojinbo", 1961, true},
		{"x/Fast.and.Furious.2009.mkv", "Fast & Furious", 2009, true},
		{"x/Batman.Begins.2005.mkv", "Batman", 2005, true},
		{"x/Antman.2015.mkv", "Ant", 2015, false},
	}
	for _, c := range cases {
		tOK, yOK := MovieFileMatches(c.path, c.title, c.year)
		if got := tOK && yOK; got != c.want {
			t.Errorf("%q vs %q: got %v want %v", c.path, c.title, got, c.want)
		}
	}
}
