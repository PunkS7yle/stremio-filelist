package media

import (
	"slices"
	"testing"
)

func TestParseEpisodes(t *testing.T) {
	tests := []struct {
		name string
		want Episodes
	}{
		{"The.Office.US.S02E05.1080p.WEB-DL.x264", Episodes{Season: 2, Episode: 5}},
		{"Show 3x07 HDTV", Episodes{Season: 3, Episode: 7}},
		{"Show.S01.1080p.BluRay.x264", Episodes{Seasons: []int{1}}},
		{"Show.S01-S03.720p.WEB", Episodes{Seasons: []int{1, 2, 3}}},
		{"Show Season 4 Complete 1080p", Episodes{Seasons: []int{4}}},
		{"Show.Complete.Series.1080p", Episodes{Complete: true}},
		// resolutions and codecs must not read as NxM episodes
		{"Movie.2019.1920x1080.x264", Episodes{}},
	}
	for _, tt := range tests {
		got := ParseEpisodes(tt.name)
		if got.Complete != tt.want.Complete || got.Season != tt.want.Season ||
			got.Episode != tt.want.Episode || !slices.Equal(got.Seasons, tt.want.Seasons) {
			t.Errorf("ParseEpisodes(%q) = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestTorrentMayContain(t *testing.T) {
	tests := []struct {
		name            string
		season, episode int
		want            bool
	}{
		{"Show.S02E05.1080p", 2, 5, true},
		{"Show.S02E06.1080p", 2, 5, false},
		{"Show.S02.1080p", 2, 5, true},
		{"Show.S01.1080p", 2, 5, false},
		{"Show.S01-S04.1080p", 2, 5, true},
		{"Show.1080p.BluRay", 2, 5, true}, // no marker: maybe a full-series pack
	}
	for _, tt := range tests {
		if got := TorrentMayContain(tt.name, tt.season, tt.episode); got != tt.want {
			t.Errorf("TorrentMayContain(%q, %d, %d) = %v, want %v", tt.name, tt.season, tt.episode, got, tt.want)
		}
	}
}

func TestFileIsEpisode(t *testing.T) {
	// The season folder name must not satisfy the match on its own.
	if FileIsEpisode("Show.S02.1080p/Show.S02E04.mkv", 2, 5) {
		t.Error("E04 file matched E05")
	}
	if !FileIsEpisode("Show.S02.1080p/Show.S02E05.mkv", 2, 5) {
		t.Error("E05 file not matched")
	}
}

func TestGuessQuality(t *testing.T) {
	tests := []struct{ name, label string }{
		{"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC", "4K Dolby Vision BluRay Remux"},
		{"Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264", "1080p WEB"},
		{"Movie.2024.HDTS.x264", "CAM"},
		{"movie.ts", "Unknown"}, // the extension is not a telesync marker
	}
	for _, tt := range tests {
		if got := GuessQuality(tt.name).Label; got != tt.label {
			t.Errorf("GuessQuality(%q) = %q, want %q", tt.name, got, tt.label)
		}
	}
	if GuessQuality("x.2160p.WEB").Score <= GuessQuality("x.1080p.BluRay.REMUX").Score {
		t.Error("4K should outrank 1080p")
	}
}

func TestSubtitleLang(t *testing.T) {
	for name, want := range map[string]string{
		"Subs/Movie.2024.ro.srt":       "rum",
		"Movie.2024.English.srt":       "eng",
		"Subs/Movie.2024.forced.ass":   "Movie.2024.forced.ass",
		"Movie.2024.1080p.WEB.RUM.srt": "rum",
	} {
		if got := SubtitleLang(name); got != want {
			t.Errorf("SubtitleLang(%q) = %q, want %q", name, got, want)
		}
	}
}
