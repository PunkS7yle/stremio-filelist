package addon

import (
	"strings"
	"testing"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/PunkS7yle/stremio-filelist/internal/filelist"
)

func TestUserConfigRoundTrip(t *testing.T) {
	in := UserConfig{Username: "ăîș user", Passkey: "k", MovieCategories: []int{4, 19}, Exclude: []string{"CAM", "Dolby Vision"}, Sort: SortSize, MaxStreams: 5}
	seg := in.Encode()
	if strings.ContainsAny(seg, "/+=") {
		t.Fatalf("segment %q is not path-safe base64url", seg)
	}
	out, err := DecodeUserConfig(seg)
	if err != nil || out.Username != in.Username || out.Sort != SortSize || len(out.Exclude) != 2 || out.MaxStreams != 5 {
		t.Fatalf("round trip: %+v, %v", out, err)
	}
	for _, bad := range []string{"not base64!", UserConfig{Sort: "random"}.Encode(), UserConfig{Exclude: []string{"720"}}.Encode()} {
		if _, err := DecodeUserConfig(bad); err == nil {
			t.Errorf("DecodeUserConfig(%q) accepted", bad)
		}
	}
}

func TestBuildStreamsExclude(t *testing.T) {
	info := &metainfo.Info{Name: "Movie.2024.2160p.WEB-DL.DV.x265", Files: []metainfo.FileInfo{
		{Path: []string{"Movie.2024.2160p.WEB-DL.DV.x265.mkv"}, Length: 4 << 30},
		{Path: []string{"Sample", "sample.mkv"}, Length: 50 << 20},
	}}
	tor := filelist.Torrent{ID: 1, Name: info.Name, Seeders: 3}

	got := buildStreams("http://x", tor, info, false, 0, 0, nil)
	if len(got) != 1 || !strings.Contains(got[0].Name, "4K Dolby Vision WEB") {
		t.Fatalf("unfiltered: %+v", got)
	}
	// Tags come from torrent and file name together: the file alone says
	// nothing about Dolby Vision here once renamed.
	info.Files[0].Path = []string{"movie.mkv"}
	for _, tag := range []string{"4K", "Dolby Vision", "HEVC"} {
		if got := buildStreams("http://x", tor, info, false, 0, 0, []string{tag}); len(got) != 0 {
			t.Errorf("exclude %q kept %d streams", tag, len(got))
		}
	}
	if got := buildStreams("http://x", tor, info, false, 0, 0, []string{"1080p", "CAM"}); len(got) != 1 {
		t.Errorf("unrelated excludes dropped the stream")
	}
}
