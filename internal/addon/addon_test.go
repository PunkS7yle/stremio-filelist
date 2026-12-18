package addon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"github.com/PunkS7yle/stremio-filelist/internal/engine"
	"github.com/PunkS7yle/stremio-filelist/internal/filelist"
)

// TestSeriesStreamEndToEnd installs the addon the way the configure form
// does (credentials in the URL, none on the server), lists streams for an
// episode inside a private season pack served by a fake FileList, then plays
// it over HTTP range requests while the data comes from a real local seeder.
func TestSeriesStreamEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Season pack on disk, seeded by a separate client.
	seedRoot := t.TempDir()
	packDir := filepath.Join(seedRoot, "Show.S01.1080p.WEB-DL.x264")
	files := map[string][]byte{
		"Show.S01E01.1080p.WEB-DL.x264.mkv": randBytes(t, 3<<20),
		"Show.S01E02.1080p.WEB-DL.x264.mkv": randBytes(t, 3<<20+12345),
		"Show.S01E02.ro.srt":                []byte("1\n00:00:01,000 --> 00:00:02,000\nSalut\n"),
		"Sample/sample.mkv":                 randBytes(t, 100<<10),
	}
	for name, data := range files {
		p := filepath.Join(packDir, filepath.FromSlash(name))
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, data, 0o644))
	}
	private := true
	info := metainfo.Info{Name: filepath.Base(packDir), PieceLength: 256 << 10, Private: &private}
	must(t, info.BuildFromFilePath(packDir))
	infoBytes, err := bencode.Marshal(info)
	must(t, err)
	torrentFile, err := bencode.Marshal(metainfo.MetaInfo{InfoBytes: infoBytes})
	must(t, err)
	mi, err := metainfo.Load(bytes.NewReader(torrentFile))
	must(t, err)

	seedCfg := torrent.NewDefaultClientConfig()
	seedCfg.DataDir = seedRoot
	seedStore := storage.NewFile(seedRoot)
	defer seedStore.Close() // the client does not close storage it was given
	seedCfg.DefaultStorage = seedStore
	seedCfg.ListenPort = 0
	seedCfg.Seed = true
	seedCfg.NoDHT = true
	seedCfg.Slogger = log
	seeder, err := torrent.NewClient(seedCfg)
	must(t, err)
	defer seeder.Close()
	seedT, err := seeder.AddTorrent(mi)
	must(t, err)
	must(t, seedT.VerifyDataContext(ctx))
	if seedT.BytesMissing() != 0 {
		t.Fatalf("seeder is missing %d bytes", seedT.BytesMissing())
	}

	// Fake FileList: one matching season pack and one other season.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// api.php takes username+passkey; download links carry the passkey only.
		if q := r.URL.Query(); q.Get("passkey") != "pk" || r.URL.Path == "/api.php" && q.Get("username") != "cfg-user" {
			http.Error(w, `{"error":"Invalid passkey/username"}`, http.StatusForbidden)
			return
		}
		switch {
		case r.URL.Path == "/api.php":
			fmt.Fprintf(w, `[
				{"id":101,"name":%q,"imdb":"tt1234567","freeleech":1,"size":6400000,"category":"Seriale HD","seeders":5,"leechers":0,"download_link":"%s/download.php?id=101&passkey=pk"},
				{"id":102,"name":"Show.S03.720p.HDTV","imdb":"tt1234567","size":1,"category":"Seriale HD","seeders":9,"leechers":0,"download_link":"%s/download.php?id=102&passkey=pk"}]`,
				info.Name, "http://"+r.Host, "http://"+r.Host)
		case r.URL.Path == "/download.php" && r.URL.Query().Get("id") == "101":
			w.Write(torrentFile)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	dlDir := filepath.Join(t.TempDir(), "dl")
	eng, err := engine.New(engine.Config{DownloadDir: dlDir, SeedTime: 3 * time.Second, Logger: log})
	must(t, err)
	defer eng.Close()
	flOpts := filelist.Options{BaseURL: fake.URL, CacheDir: t.TempDir(), SearchTTL: time.Minute} // no server credentials
	srv := httptest.NewServer(New(Config{SeriesCategories: filelist.SeriesCategories, MaxTorrents: 10, Readahead: 1 << 20}, flOpts, eng, log).Handler())
	defer srv.Close()

	// Unconfigured: Stremio must be sent to the configure page first.
	var man struct{ BehaviorHints map[string]bool }
	resp := get(t, ctx, srv.URL+"/manifest.json", nil)
	must(t, json.NewDecoder(resp.Body).Decode(&man))
	resp.Body.Close()
	if !man.BehaviorHints["configurable"] || !man.BehaviorHints["configurationRequired"] {
		t.Fatalf("unconfigured manifest hints %v", man.BehaviorHints)
	}

	base := srv.URL + "/" + UserConfig{Username: "cfg-user", Passkey: "pk", Sort: SortSeeders}.Encode()
	resp = get(t, ctx, base+"/manifest.json", nil)
	must(t, json.NewDecoder(resp.Body).Decode(&man))
	resp.Body.Close()
	if man.BehaviorHints["configurationRequired"] {
		t.Fatal("configured manifest still requires configuration")
	}

	resp = get(t, ctx, base+"/stream/series/tt1234567:1:2.json", nil)
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("missing CORS header")
	}
	var list struct{ Streams []Stream }
	must(t, json.NewDecoder(resp.Body).Decode(&list))
	resp.Body.Close()
	if len(list.Streams) != 1 {
		t.Fatalf("got %d streams, want 1 (S01E02 only): %+v", len(list.Streams), list.Streams)
	}
	st := list.Streams[0]
	// Play links keep the config so the player's requests use the same account.
	if !strings.HasPrefix(st.URL, base+"/play/101/") || !strings.HasSuffix(st.URL, "/Show.S01E02.1080p.WEB-DL.x264.mkv") ||
		!strings.Contains(st.Name, "1080p WEB") || !st.BehaviorHints.NotWebReady || st.BehaviorHints.VideoSize != 3<<20+12345 {
		t.Fatalf("unexpected stream %+v", st)
	}
	if len(st.Subtitles) != 1 || st.Subtitles[0].Lang != "rum" {
		t.Fatalf("unexpected subtitles %+v", st.Subtitles)
	}

	// The engine gets peers from the tracker in real use; here, point both
	// clients at each other once the torrent is active.
	var index int
	_, err = fmt.Sscanf(strings.TrimPrefix(st.URL, base+"/play/101/"), "%d/", &index)
	must(t, err)
	f, release, err := eng.Open(mi, index)
	must(t, err)
	f.Torrent().AddPeers([]torrent.PeerInfo{{Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: seeder.LocalPort()}, Trusted: true}})
	seedT.AddPeers([]torrent.PeerInfo{{Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: eng.ListenPort()}, Trusted: true}})
	release()

	want := files["Show.S01E02.1080p.WEB-DL.x264.mkv"]

	resp = get(t, ctx, st.URL, http.Header{"Range": {"bytes=1000000-1999999"}})
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(t, err)
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, want[1000000:2000000]) ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000000-1999999/%d", len(want)) {
		t.Fatalf("range request: status %d, %d bytes, Content-Range %q", resp.StatusCode, len(body), resp.Header.Get("Content-Range"))
	}

	// Seek back to the start, as players do for the container header.
	resp = get(t, ctx, st.URL, nil)
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	must(t, err)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, want) || resp.Header.Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("full request: status %d, %d bytes, type %q", resp.StatusCode, len(body), resp.Header.Get("Content-Type"))
	}

	sub := get(t, ctx, st.Subtitles[0].URL, nil)
	body, _ = io.ReadAll(sub.Body)
	sub.Body.Close()
	if !bytes.Equal(body, files["Show.S01E02.ro.srt"]) {
		t.Fatalf("subtitle body %q", body)
	}

	// Handlers release their stream just after the last byte is written.
	stats := eng.Stats()
	for deadline := time.Now().Add(2 * time.Second); len(stats) == 1 && stats[0].Streams != 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		stats = eng.Stats()
	}
	if len(stats) != 1 || stats[0].Streams != 0 || stats[0].Completed < int64(len(want)) {
		t.Fatalf("unexpected stats %+v", stats)
	}

	// After SeedTime without streams the torrent is dropped and, without
	// KeepFiles, its data deleted.
	dataDir := filepath.Join(dlDir, mi.HashInfoBytes().HexString())
	if _, err := os.Stat(dataDir); err != nil {
		t.Fatalf("torrent data not under %s: %v", dataDir, err)
	}
	for deadline := time.Now().Add(10 * time.Second); len(eng.Stats()) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("idle torrent not dropped after SeedTime")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("torrent data still present after drop: %v", err)
	}
}

func get(t *testing.T, ctx context.Context, url string, h http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	must(t, err)
	for k, v := range h {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	return resp
}

func randBytes(t *testing.T, n int) []byte {
	b := make([]byte, n)
	_, err := rand.Read(b)
	must(t, err)
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
