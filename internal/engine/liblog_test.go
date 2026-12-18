package engine

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A tracker rejecting the client (FileList's whitelist) must show up in the
// log at the default level, and an accepted announce with the swarm counts;
// the announce URL's passkey must not.
func TestTrackerAnnounceLogged(t *testing.T) {
	const passkey = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name  string
		reply map[string]any
		want  []string
	}{
		{"failure", map[string]any{"failure reason": "Your client is not on the whitelist!"},
			[]string{"level=WARN", `msg="tracker announce failed"`, "not on the whitelist", "torrent.name=movie.mkv"}},
		{"success", map[string]any{"interval": 1800, "complete": 7, "incomplete": 2, "peers": ""},
			[]string{"level=INFO", `msg="tracker announced"`, "seeders=7", "leechers=2", "peers=0", "torrent.name=movie.mkv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := bencode.Marshal(tc.reply)
				w.Write(b)
			}))
			defer tracker.Close()

			private := true
			info := metainfo.Info{Name: "movie.mkv", Length: 1 << 20, PieceLength: 256 << 10, Pieces: make([]byte, 20*4), Private: &private}
			infoBytes, err := bencode.Marshal(info)
			if err != nil {
				t.Fatal(err)
			}
			mi := &metainfo.MetaInfo{InfoBytes: infoBytes, Announce: tracker.URL + "/" + passkey + "/announce?passkey=" + passkey}

			var logs syncBuffer
			e, err := New(Config{DownloadDir: t.TempDir(), SeedTime: time.Hour, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			f, release, err := e.Open(mi, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			rd := f.NewReader()
			defer rd.Close()

			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(logs.String(), tc.want[1]) {
				if time.Now().After(deadline) {
					t.Fatalf("no %s line in:\n%s", tc.want[1], logs.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			out := logs.String()
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("log lacks %q:\n%s", w, out)
				}
			}
			if !strings.Contains(out, "tracker="+tracker.URL+" ") {
				t.Errorf("tracker not logged as scheme and host:\n%s", out)
			}
			if strings.Contains(out, passkey) {
				t.Errorf("passkey leaked into the log:\n%s", out)
			}
		})
	}
}
