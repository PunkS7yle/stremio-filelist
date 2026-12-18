package filelist

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

const passkey = "s3cr3tpasskey"

func newClient(t *testing.T, base string) *Client {
	t.Helper()
	c, err := New(Options{BaseURL: base, Username: "user", Passkey: passkey, CacheDir: t.TempDir(), SearchTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSearchIMDb(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("action") != "search-torrents" || q.Get("type") != "imdb" || q.Get("query") != "tt0111161" ||
			q.Get("category") != "4,19" || q.Get("passkey") != passkey {
			t.Errorf("unexpected query %v", q)
		}
		// Flags as integers and as booleans: both forms are seen in the wild.
		w.Write([]byte(`[{"id":7,"name":"The.Shawshank.Redemption.1994.1080p.BluRay","imdb":"tt0111161",
			"freeleech":1,"doubleup":false,"internal":0,"moderated":true,"size":12345,"category":"Filme HD",
			"seeders":42,"leechers":1,"download_link":"https://filelist.io/download.php?id=7&passkey=x"}]`))
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)

	for range 2 {
		got, err := c.SearchIMDb(context.Background(), "tt0111161", []int{4, 19})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != 7 || !bool(got[0].Freeleech) || bool(got[0].DoubleUp) || got[0].Seeders != 42 {
			t.Fatalf("unexpected result %+v", got)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("API called %d times, want 1 (second search should hit the cache)", n)
	}
}

func TestSearchIMDbErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"Invalid passkey/username"}`))
	}))
	c := newClient(t, srv.URL)

	_, err := c.SearchIMDb(context.Background(), "tt1", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 403 || apiErr.Message != "Invalid passkey/username" {
		t.Fatalf("got %v, want APIError 403", err)
	}

	// Transport errors carry the request URL; the passkey must not leak into logs.
	srv.Close()
	_, err = c.SearchIMDb(context.Background(), "tt2", nil)
	if err == nil || strings.Contains(err.Error(), passkey) {
		t.Fatalf("transport error leaks passkey or is nil: %v", err)
	}
}

func TestMetaInfoCacheAndFallbackLink(t *testing.T) {
	info := metainfo.Info{Name: "a.mkv", Length: 3, PieceLength: 16384, Pieces: make([]byte, 20)}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	torrentBytes, err := bencode.Marshal(metainfo.MetaInfo{InfoBytes: infoBytes, Announce: "http://tracker/announce"})
	if err != nil {
		t.Fatal(err)
	}

	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/download.php" || r.URL.Query().Get("id") != "9" || r.URL.Query().Get("passkey") != passkey {
			http.Error(w, "<html>login</html>", http.StatusOK) // FileList answers bad links with HTML
			return
		}
		downloads.Add(1)
		w.Write(torrentBytes)
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)

	for range 2 {
		mi, err := c.MetaInfo(context.Background(), 9, "") // empty link: built from ID + passkey
		if err != nil {
			t.Fatal(err)
		}
		if mi.HashInfoBytes() != metainfo.HashBytes(infoBytes) {
			t.Fatal("wrong torrent returned")
		}
	}
	if n := downloads.Load(); n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
	if _, err := c.MetaInfo(context.Background(), 10, ""); err == nil {
		t.Error("HTML response accepted as a torrent")
	}
}
