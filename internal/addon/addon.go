// Package addon implements the Stremio addon protocol (manifest + stream
// resource) on top of FileList search and the local torrent engine.
package addon

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/PunkS7yle/stremio-filelist/internal/engine"
	"github.com/PunkS7yle/stremio-filelist/internal/filelist"
	"github.com/PunkS7yle/stremio-filelist/internal/media"
)

// Version is reported in the manifest and on the configure page. Release
// builds set it with -ldflags "-X …/internal/addon.Version=x.y.z"; Stremio
// expects semver.
var Version = "0.0.0-dev"

type Config struct {
	// Categories searched when an install's config does not pick any.
	MovieCategories  []int
	SeriesCategories []int
	// MaxTorrents caps how many search results (best seeded first) get their
	// .torrent fetched to list files.
	MaxTorrents int
	// PublicURL overrides the base of stream URLs; by default the Host the
	// request came in on is used.
	PublicURL string
	Readahead int64
	// LANURL is the HTTPS base other devices (TV, phone) reach the addon on;
	// empty when the HTTPS listener is off.
	LANURL string
}

type Server struct {
	cfg Config
	// flOpts holds the server's own FileList credentials (possibly empty) and
	// the shared client settings; CacheDir is the root of per-account caches.
	flOpts filelist.Options
	eng    *engine.Engine
	log    *slog.Logger

	mu      sync.Mutex
	clients map[[sha256.Size]byte]*filelist.Client
}

func New(cfg Config, flOpts filelist.Options, eng *engine.Engine, log *slog.Logger) *Server {
	return &Server{cfg: cfg, flOpts: flOpts, eng: eng, log: log, clients: map[[sha256.Size]byte]*filelist.Client{}}
}

var errNoCredentials = errors.New("no FileList credentials: configure the addon or start it with FILELIST_USERNAME/FILELIST_PASSKEY")

func (rc requestConfig) credentials(s *Server) (user, pass string) {
	if rc.Username != "" && rc.Passkey != "" {
		return rc.Username, rc.Passkey
	}
	return s.flOpts.Username, s.flOpts.Passkey
}

// client returns the FileList client for the request's account. Each account
// gets its own search cache and .torrent directory: cached .torrent files
// embed the passkey of whoever downloaded them.
func (s *Server) client(rc requestConfig) (*filelist.Client, error) {
	user, pass := rc.credentials(s)
	if user == "" || pass == "" {
		return nil, errNoCredentials
	}
	key := sha256.Sum256([]byte(user + "\x00" + pass))
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.clients[key]; ok {
		return c, nil
	}
	opts := s.flOpts
	opts.Username, opts.Passkey = user, pass
	opts.CacheDir = filepath.Join(s.flOpts.CacheDir, hex.EncodeToString(key[:6]))
	c, err := filelist.New(opts)
	if err != nil {
		return nil, err
	}
	s.clients[key] = c
	return c, nil
}

// Top-level routes; any other first path segment is an encoded UserConfig.
var routes = map[string]bool{"manifest.json": true, "configure": true, "stream": true, "play": true, "stats": true}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.configure)
	mux.HandleFunc("GET /configure", s.configure)
	mux.HandleFunc("GET /manifest.json", s.manifest)
	mux.HandleFunc("GET /stream/{type}/{id}", s.streams)
	mux.HandleFunc("GET /play/{id}/{index}/{name}", s.play)
	mux.HandleFunc("GET /stats", s.stats)
	return s.accessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Stremio web and the shell fetch addons cross-origin.
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "*")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		seg, rest, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if !found || routes[seg] {
			mux.ServeHTTP(w, r)
			return
		}
		uc, err := DecodeUserConfig(seg)
		if err != nil {
			http.Error(w, "invalid addon config in URL: "+err.Error(), http.StatusNotFound)
			return
		}
		r2 := r.WithContext(context.WithValue(r.Context(), configKey{}, requestConfig{UserConfig: uc, segment: seg}))
		r2.URL = new(url.URL)
		*r2.URL = *r.URL
		r2.URL.Path = "/" + rest
		if _, rawRest, ok := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/"); ok {
			r2.URL.RawPath = "/" + rawRest
		}
		mux.ServeHTTP(w, r2)
	}))
}

// accessLog logs every request once it is done, with the config segment of
// the path (which can hold a passkey) replaced by "{config}". Failed requests
// log as Warn.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		p := r.URL.Path
		if seg, rest, found := strings.Cut(strings.TrimPrefix(p, "/"), "/"); seg != "" && !routes[seg] {
			p = "/{config}"
			if found {
				p += "/" + rest
			}
		}
		status := cmp.Or(rec.status, http.StatusOK)
		level := slog.LevelInfo
		if status >= http.StatusBadRequest {
			level = slog.LevelWarn
		}
		s.log.Log(r.Context(), level, "http",
			"method", r.Method,
			"path", p,
			"status", status,
			"bytes", rec.bytes,
			"took", time.Since(start).Round(time.Millisecond),
			"remote", r.RemoteAddr,
			"agent", r.UserAgent())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection's writer.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) manifest(w http.ResponseWriter, r *http.Request) {
	user, pass := configFrom(r.Context()).credentials(s)
	writeJSON(w, map[string]any{
		"id":          "community.filelist.local",
		"version":     Version,
		"name":        "FileList Local",
		"description": "Streams movies and series from FileList.io through a torrent client running on your computer.",
		"logo":        "https://filelist.io/favicon.ico",
		"resources":   []string{"stream"},
		"types":       []string{"movie", "series"},
		"idPrefixes":  []string{"tt"},
		"catalogs":    []any{},
		"behaviorHints": map[string]bool{
			"configurable":          true,
			"configurationRequired": user == "" || pass == "",
		},
	})
}

//go:embed configure.html
var configureHTML string

var configureTmpl = template.Must(template.New("configure").Parse(configureHTML))

type choice struct {
	Value   string
	Label   string
	Checked bool
}

func (s *Server) configure(w http.ResponseWriter, r *http.Request) {
	rc := configFrom(r.Context())
	cats := func(all []filelist.Category, picked, def []int) []choice {
		if len(picked) == 0 {
			picked = def
		}
		out := make([]choice, len(all))
		for i, c := range all {
			out[i] = choice{strconv.Itoa(c.ID), c.Name, slices.Contains(picked, c.ID)}
		}
		return out
	}
	tags := make([]choice, len(media.FilterTags))
	for i, t := range media.FilterTags {
		tags[i] = choice{t, t, slices.Contains(rc.Exclude, t)}
	}
	sorts := []choice{
		{SortQuality, "Quality, then seeders", false},
		{SortSeeders, "Seeders", false},
		{SortSize, "Size", false},
	}
	for i := range sorts {
		sorts[i].Checked = sorts[i].Value == rc.sort()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store") // may hold a passkey
	err := configureTmpl.Execute(w, map[string]any{
		"Version":              Version,
		"Config":               rc.UserConfig,
		"ServerHasCredentials": s.flOpts.Username != "" && s.flOpts.Passkey != "",
		"MovieCategories":      cats(filelist.MovieCategoryChoices, rc.MovieCategories, s.cfg.MovieCategories),
		"SeriesCategories":     cats(filelist.SeriesCategoryChoices, rc.SeriesCategories, s.cfg.SeriesCategories),
		"Tags":                 tags,
		"Sorts":                sorts,
		"LANURL":               s.cfg.LANURL,
	})
	if err != nil {
		s.log.Error("rendering configure page", "err", err)
	}
}

func (s *Server) stats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"torrents": s.eng.Stats()})
}

// Stream is a Stremio stream object.
type Stream struct {
	Name          string        `json:"name"`
	Description   string        `json:"description"`
	URL           string        `json:"url"`
	Subtitles     []Subtitle    `json:"subtitles,omitempty"`
	BehaviorHints BehaviorHints `json:"behaviorHints"`
}

type Subtitle struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	Lang string `json:"lang"`
}

type BehaviorHints struct {
	BingeGroup  string `json:"bingeGroup,omitempty"`
	NotWebReady bool   `json:"notWebReady,omitempty"`
	Filename    string `json:"filename,omitempty"`
	VideoSize   int64  `json:"videoSize,omitempty"`
}

type rankedStream struct {
	Stream
	score   int
	seeders int
	size    int64
}

func (s *Server) streams(w http.ResponseWriter, r *http.Request) {
	typ := r.PathValue("type")
	id := strings.TrimSuffix(r.PathValue("id"), ".json")
	imdbID, season, episode, ok := parseID(typ, id)
	if !ok {
		writeJSON(w, map[string]any{"streams": []Stream{}})
		return
	}
	rc := configFrom(r.Context())
	categories := orDefault(rc.MovieCategories, s.cfg.MovieCategories)
	if typ == "series" {
		categories = orDefault(rc.SeriesCategories, s.cfg.SeriesCategories)
	}

	fl, err := s.client(rc)
	if err != nil {
		s.log.Error("stream request", "err", err)
		writeJSON(w, map[string]any{"streams": []Stream{}})
		return
	}
	results, err := fl.SearchIMDb(r.Context(), imdbID, categories)
	if err != nil {
		s.log.Error("filelist search failed", "imdb", imdbID, "err", err)
		writeJSON(w, map[string]any{"streams": []Stream{}})
		return
	}

	candidates := results[:0:0]
	for _, t := range results {
		if t.Seeders == 0 || rc.FreeleechOnly && !bool(t.Freeleech) {
			continue
		}
		if typ == "series" && !media.TorrentMayContain(t.Name, season, episode) {
			continue
		}
		candidates = append(candidates, t)
	}
	slices.SortStableFunc(candidates, func(a, b filelist.Torrent) int { return cmp.Compare(b.Seeders, a.Seeders) })
	if s.cfg.MaxTorrents > 0 && len(candidates) > s.cfg.MaxTorrents {
		candidates = candidates[:s.cfg.MaxTorrents]
	}

	base := s.baseURL(r) + rc.prefix()
	perTorrent := make([][]rankedStream, len(candidates))
	var wg sync.WaitGroup
	for i, t := range candidates {
		wg.Go(func() {
			mi, err := fl.MetaInfo(r.Context(), t.ID, t.DownloadLink)
			if err != nil {
				s.log.Warn("fetching torrent", "id", t.ID, "err", err)
				return
			}
			info, err := mi.UnmarshalInfo()
			if err != nil {
				s.log.Warn("reading torrent info", "id", t.ID, "err", err)
				return
			}
			perTorrent[i] = buildStreams(base, t, &info, typ == "series", season, episode, rc.Exclude)
		})
	}
	wg.Wait()

	var ranked []rankedStream
	for _, rs := range perTorrent {
		ranked = append(ranked, rs...)
	}
	slices.SortStableFunc(ranked, func(a, b rankedStream) int {
		quality, seeders, size := cmp.Compare(b.score, a.score), cmp.Compare(b.seeders, a.seeders), cmp.Compare(b.size, a.size)
		switch rc.sort() {
		case SortSeeders:
			return cmp.Or(seeders, quality, size)
		case SortSize:
			return cmp.Or(size, quality, seeders)
		}
		return cmp.Or(quality, seeders, size)
	})
	if rc.MaxStreams > 0 && len(ranked) > rc.MaxStreams {
		ranked = ranked[:rc.MaxStreams]
	}
	out := make([]Stream, len(ranked))
	for i, rs := range ranked {
		out[i] = rs.Stream
	}
	s.log.Info("streams", "type", typ, "id", id, "results", len(results), "candidates", len(candidates), "streams", len(out))
	writeJSON(w, map[string]any{"streams": out})
}

// orDefault keeps an empty category pick from widening the search to every
// FileList category (api.php without category searches all of them).
func orDefault(picked, def []int) []int {
	if len(picked) > 0 {
		return picked
	}
	return def
}

// parseID splits "tt0111161" (movie) or "tt0944947:1:2" (series).
func parseID(typ, id string) (imdbID string, season, episode int, ok bool) {
	parts := strings.Split(id, ":")
	if !strings.HasPrefix(parts[0], "tt") {
		return "", 0, 0, false
	}
	switch {
	case typ == "movie" && len(parts) == 1:
		return parts[0], 0, 0, true
	case typ == "series" && len(parts) == 3:
		s, err1 := strconv.Atoi(parts[1])
		e, err2 := strconv.Atoi(parts[2])
		return parts[0], s, e, err1 == nil && err2 == nil
	}
	return "", 0, 0, false
}

type torrentFile struct {
	index int
	path  string
	size  int64
}

func buildStreams(base string, t filelist.Torrent, info *metainfo.Info, series bool, season, episode int, exclude []string) []rankedStream {
	var videos, subs []torrentFile
	var videoBytes int64
	for i, fi := range info.UpvertedFiles() {
		f := torrentFile{index: i, path: fi.DisplayPath(info), size: fi.Length}
		switch {
		case media.IsVideo(f.path):
			if series && !media.FileIsEpisode(f.path, season, episode) {
				continue
			}
			videos = append(videos, f)
			videoBytes += f.size
		case media.IsSubtitle(f.path):
			if series && season > 0 && !subtitleForEpisode(f.path, season, episode) {
				continue
			}
			subs = append(subs, f)
		}
	}
	// Drop samples and extras: anything well below the average video size.
	threshold := videoBytes / int64(len(videos)+1)
	videos = slices.DeleteFunc(videos, func(f torrentFile) bool { return f.size <= threshold })

	playURL := func(f torrentFile) string {
		return fmt.Sprintf("%s/play/%d/%d/%s", base, t.ID, f.index, url.PathEscape(path.Base(f.path)))
	}
	subtitles := make([]Subtitle, len(subs))
	for i, f := range subs {
		subtitles[i] = Subtitle{ID: fmt.Sprintf("fl%d-%d", t.ID, f.index), URL: playURL(f), Lang: media.SubtitleLang(f.path)}
	}

	var flags []string
	if t.Freeleech {
		flags = append(flags, "🆓 Freeleech")
	}
	if t.DoubleUp {
		flags = append(flags, "2x Upload")
	}
	if t.Internal {
		flags = append(flags, "Internal")
	}

	out := make([]rankedStream, 0, len(videos))
	for _, f := range videos {
		// Torrent and file names each carry part of the story (a pack named
		// "1080p" with plain episode files, or the other way round).
		q := media.GuessQuality(t.Name + " " + path.Base(f.path))
		if slices.ContainsFunc(q.Tags, func(tag string) bool { return slices.Contains(exclude, tag) }) {
			continue
		}
		lines := []string{t.Name}
		if len(videos) > 1 || series {
			lines = append(lines, path.Base(f.path))
		}
		lines = append(lines,
			fmt.Sprintf("💾 %s  👤 %d  ⬇️ %d", media.ReadableSize(f.size), t.Seeders, t.Leechers),
			strings.Join(append([]string{"📁 " + t.Category}, flags...), "  "))
		out = append(out, rankedStream{
			Stream: Stream{
				Name:        "FileList\n" + q.Label,
				Description: strings.Join(lines, "\n"),
				URL:         playURL(f),
				Subtitles:   subtitles,
				BehaviorHints: BehaviorHints{
					BingeGroup:  "filelist|" + t.Name,
					NotWebReady: !media.WebReady(f.path),
					Filename:    path.Base(f.path),
					VideoSize:   f.size,
				},
			},
			score:   q.Score,
			seeders: t.Seeders,
			size:    f.size,
		})
	}
	return out
}

// subtitleForEpisode keeps subtitles of the episode, and ones that name no
// episode at all.
func subtitleForEpisode(p string, season, episode int) bool {
	e := media.ParseEpisodes(path.Base(p))
	return e.Season == 0 || e.Season == season && e.Episode == episode
}

func (s *Server) play(w http.ResponseWriter, r *http.Request) {
	id, err1 := strconv.ParseInt(r.PathValue("id"), 10, 64)
	index, err2 := strconv.Atoi(r.PathValue("index"))
	if err1 != nil || err2 != nil {
		http.NotFound(w, r)
		return
	}
	fl, err := s.client(configFrom(r.Context()))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	// Cached by the stream listing; after a restart this re-fetches by ID.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	mi, err := fl.MetaInfo(ctx, id, "")
	cancel()
	if err != nil {
		s.log.Error("play: fetching torrent", "id", id, "err", err)
		http.Error(w, "torrent unavailable", http.StatusBadGateway)
		return
	}
	f, release, err := s.eng.Open(mi, index)
	if err != nil {
		s.log.Error("play: opening torrent", "id", id, "err", err)
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer release()

	rd := f.NewReader()
	defer rd.Close()
	rd.SetContext(r.Context()) // a closed player connection cancels blocked reads
	rd.SetResponsive()
	rd.SetReadahead(s.cfg.Readahead)

	s.log.Info("stream opened", "torrent", f.Torrent().Name(), "file", f.DisplayPath(),
		"range", cmp.Or(r.Header.Get("Range"), "none"), "remote", r.RemoteAddr)
	w.Header().Set("Content-Type", media.ContentType(f.DisplayPath()))
	http.ServeContent(w, r, "", time.Time{}, rd)
}

func (s *Server) baseURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}
