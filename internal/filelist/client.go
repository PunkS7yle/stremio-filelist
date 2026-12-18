// Package filelist talks to the FileList.io JSON API (api.php) and downloads
// .torrent files with the user's passkey, caching both.
package filelist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

const DefaultBaseURL = "https://filelist.io"

// Category IDs from the FileList API documentation.
var (
	MovieCategories  = []int{1, 4, 6, 19, 20, 26} // SD, HD, 4K, HD-RO, Blu-Ray, 4K Blu-Ray (DVD/ISO and 3D left out)
	SeriesCategories = []int{21, 23, 27}          // Seriale HD, SD, 4K
)

type Category struct {
	ID   int
	Name string
}

// Video categories that can hold streamable files, for configuration forms.
// DVD categories (2, 3) are left out: their VOB/ISO files are not streamed.
var (
	MovieCategoryChoices = []Category{
		{1, "Filme SD"}, {4, "Filme HD"}, {19, "Filme HD-RO"}, {6, "Filme 4K"}, {20, "Filme Blu-Ray"},
		{26, "Filme 4K Blu-Ray"}, {25, "Filme 3D"}, {15, "Desene"}, {24, "Anime"}, {16, "Docs"},
	}
	SeriesCategoryChoices = []Category{
		{21, "Seriale HD"}, {23, "Seriale SD"}, {27, "Seriale 4K"}, {15, "Desene"}, {24, "Anime"}, {16, "Docs"},
	}
)

// Torrent is one row of a search-torrents response.
type Torrent struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	IMDb             string `json:"imdb"`
	Freeleech        Flag   `json:"freeleech"`
	DoubleUp         Flag   `json:"doubleup"`
	Internal         Flag   `json:"internal"`
	Moderated        Flag   `json:"moderated"`
	UploadDate       string `json:"upload_date"`
	DownloadLink     string `json:"download_link"`
	Size             int64  `json:"size"`
	Category         string `json:"category"`
	Seeders          int    `json:"seeders"`
	Leechers         int    `json:"leechers"`
	TimesCompleted   int    `json:"times_completed"`
	Files            int    `json:"files"`
	SmallDescription string `json:"small_description"`
}

// Flag accepts the API's 0/1 integers as well as JSON booleans.
type Flag bool

func (f *Flag) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "1", "true", `"1"`:
		*f = true
	case "0", "false", `"0"`, "null":
		*f = false
	default:
		return fmt.Errorf("filelist: unexpected flag value %s", b)
	}
	return nil
}

// APIError is an error reported by api.php (bad credentials, rate limit, ...).
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("filelist api: HTTP %d: %s", e.Status, e.Message)
}

type Options struct {
	BaseURL    string // default DefaultBaseURL
	Username   string
	Passkey    string
	CacheDir   string        // .torrent files are kept here, keyed by FileList ID
	SearchTTL  time.Duration // api.php allows 150 calls/hour, so results are reused
	HTTPClient *http.Client
}

type Client struct {
	opts     Options
	http     *http.Client
	mu       sync.Mutex
	searches map[string]*search
	fetchSem chan struct{}
}

type search struct {
	done     chan struct{}
	at       time.Time
	torrents []Torrent
	err      error
}

func New(opts Options) (*Client, error) {
	if opts.Username == "" || opts.Passkey == "" {
		return nil, errors.New("filelist: username and passkey are required")
	}
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultBaseURL
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
		return nil, err
	}
	return &Client{
		opts:     opts,
		http:     opts.HTTPClient,
		searches: map[string]*search{},
		fetchSem: make(chan struct{}, 6),
	}, nil
}

// SearchIMDb returns the torrents FileList has for an IMDb ID within the
// categories. Identical concurrent calls share one API request, and results
// are reused for SearchTTL.
func (c *Client) SearchIMDb(ctx context.Context, imdbID string, categories []int) ([]Torrent, error) {
	key := imdbID + "|" + joinInts(categories)

	c.mu.Lock()
	if s, ok := c.searches[key]; ok {
		select {
		case <-s.done:
			if time.Since(s.at) < c.opts.SearchTTL {
				c.mu.Unlock()
				return s.torrents, nil
			}
		default:
			c.mu.Unlock()
			select {
			case <-s.done:
				return s.torrents, s.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	for k, s := range c.searches { // drop expired entries while holding the lock anyway
		select {
		case <-s.done:
			if time.Since(s.at) >= c.opts.SearchTTL {
				delete(c.searches, k)
			}
		default:
		}
	}
	s := &search{done: make(chan struct{})}
	c.searches[key] = s
	c.mu.Unlock()

	// Waiters share this request, so one caller going away must not cancel it.
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.http.Timeout+time.Second)
	defer cancel()
	s.torrents, s.err = c.searchIMDb(reqCtx, imdbID, categories)
	s.at = time.Now()
	close(s.done)
	if s.err != nil {
		c.mu.Lock()
		if c.searches[key] == s {
			delete(c.searches, key)
		}
		c.mu.Unlock()
	}
	return s.torrents, s.err
}

func (c *Client) searchIMDb(ctx context.Context, imdbID string, categories []int) ([]Torrent, error) {
	q := url.Values{
		"username": {c.opts.Username},
		"passkey":  {c.opts.Passkey},
		"action":   {"search-torrents"},
		"type":     {"imdb"},
		"query":    {imdbID},
	}
	if len(categories) > 0 {
		q.Set("category", joinInts(categories))
	}
	body, status, err := c.get(ctx, c.opts.BaseURL+"/api.php?"+q.Encode(), 16<<20)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(body)
	if status != http.StatusOK || bytes.HasPrefix(trimmed, []byte("{")) {
		var e struct {
			Error string `json:"error"`
		}
		msg := http.StatusText(status)
		if json.Unmarshal(trimmed, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, &APIError{Status: status, Message: msg}
	}
	var torrents []Torrent
	if err := json.Unmarshal(trimmed, &torrents); err != nil {
		return nil, fmt.Errorf("filelist api: decoding response: %w", err)
	}
	return torrents, nil
}

// DownloadURL is the passkey download link FileList uses in download_link.
func (c *Client) DownloadURL(id int64) string {
	return c.opts.BaseURL + "/download.php?" + url.Values{
		"id":      {strconv.FormatInt(id, 10)},
		"passkey": {c.opts.Passkey},
	}.Encode()
}

// MetaInfo returns the .torrent of a FileList ID from the disk cache, fetching
// it from link (or DownloadURL when link is empty) on a miss.
func (c *Client) MetaInfo(ctx context.Context, id int64, link string) (*metainfo.MetaInfo, error) {
	file := filepath.Join(c.opts.CacheDir, strconv.FormatInt(id, 10)+".torrent")
	if mi, err := metainfo.LoadFromFile(file); err == nil {
		return mi, nil
	}
	if link == "" {
		link = c.DownloadURL(id)
	}

	select {
	case c.fetchSem <- struct{}{}:
		defer func() { <-c.fetchSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	body, status, err := c.get(ctx, link, 32<<20)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("filelist: torrent %d: HTTP %d", id, status)
	}
	mi, err := metainfo.Load(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("filelist: torrent %d: not a torrent file: %w", id, err)
	}
	if _, err := mi.UnmarshalInfo(); err != nil {
		return nil, fmt.Errorf("filelist: torrent %d: bad info dictionary: %w", id, err)
	}

	tmp, err := os.CreateTemp(c.opts.CacheDir, "dl-*.tmp")
	if err != nil {
		return nil, err
	}
	_, werr := tmp.Write(body)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), file)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return nil, werr
	}
	return mi, nil
}

// get performs a GET and keeps the passkey out of returned errors: *url.Error
// embeds the full request URL.
func (c *Client) get(ctx context.Context, rawURL string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, errors.New("filelist: invalid request URL")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("filelist: %s %s: %w", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, 0, fmt.Errorf("filelist: reading %s: %w", req.URL.Path, err)
	}
	return body, resp.StatusCode, nil
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}
