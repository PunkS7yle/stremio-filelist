package engine

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// Shutting down must tell the tracker we left, with the final totals, the way
// a regular client does; otherwise the last interval's transfer goes
// unreported and a ghost peer stays listed.
func TestCloseSendsStoppedAnnounce(t *testing.T) {
	announces := make(chan url.Values, 16)
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		announces <- r.URL.Query()
		b, _ := bencode.Marshal(map[string]any{"interval": 1800, "peers": ""})
		w.Write(b)
	}))
	defer tracker.Close()

	private := true
	info := metainfo.Info{Name: "movie.mkv", Length: 1 << 20, PieceLength: 256 << 10, Pieces: make([]byte, 20*4), Private: &private}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes, Announce: tracker.URL + "/announce"}

	e, err := New(Config{DownloadDir: t.TempDir(), SeedTime: time.Hour, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	f, release, err := e.Open(mi, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	rd := f.NewReader() // a stream in progress: the torrent wants peers
	defer rd.Close()

	next := func(what string) url.Values {
		t.Helper()
		select {
		case q := <-announces:
			return q
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s announce", what)
			return nil
		}
	}
	if ev := next("started").Get("event"); ev != "started" {
		t.Fatalf("first announce event %q, want started", ev)
	}

	start := time.Now()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > StopAnnounceTimeout/2 {
		t.Errorf("Close took %v: the wait did not notice the stopped announce finishing", took)
	}
	select {
	case q := <-announces:
		if q.Get("event") != "stopped" || q.Get("left") != "1048576" || q.Get("uploaded") == "" || q.Get("downloaded") == "" {
			t.Fatalf("unexpected announce after Close: %v", q)
		}
	default:
		t.Fatal("Close returned without a stopped announce reaching the tracker")
	}
}
