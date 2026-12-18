// Package engine runs the local BitTorrent client (anacrolix/torrent) that
// downloads FileList torrents on demand and serves their files as streams.
package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"github.com/PunkS7yle/stremio-filelist/internal/media"
)

type Config struct {
	DownloadDir string
	ListenPort  int // 0 picks a free port
	// KeepFiles leaves downloaded data on disk after a torrent is dropped.
	KeepFiles bool
	// SeedTime keeps a torrent connected (and seeding) after its last stream closes.
	SeedTime      time.Duration
	DownloadLimit int64 // bytes/s, 0 = unlimited
	UploadLimit   int64 // bytes/s, 0 = unlimited
	MaxConns      int   // established peer connections per torrent, 0 = library default
	// Client identity announced to trackers and peers; empty keeps the
	// anacrolix defaults. Private trackers may only accept whitelisted clients.
	PeerIDPrefix string
	UserAgent    string
	Logger       *slog.Logger // engine events; default slog.Default()
	// LibraryLogger receives anacrolix/torrent's own logs; default Logger.
	LibraryLogger *slog.Logger
}

type Engine struct {
	cfg   Config
	log   *slog.Logger
	cl    *torrent.Client
	store storage.ClientImplCloser

	mu       sync.Mutex
	torrents map[metainfo.Hash]*active

	stop chan struct{}
	done chan struct{}
}

type active struct {
	t         *torrent.Torrent
	streams   int
	idleSince time.Time
	// Totals at the previous status line, for transfer rates.
	statusAt                         time.Time
	statusDownloaded, statusUploaded int64
}

func New(cfg Config) (*Engine, error) {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	if !cfg.KeepFiles {
		// Leftovers from a previous run that did not shut down cleanly.
		if err := os.RemoveAll(cfg.DownloadDir); err != nil {
			return nil, fmt.Errorf("engine: clearing %s: %w", cfg.DownloadDir, err)
		}
	}
	if err := os.MkdirAll(cfg.DownloadDir, 0o755); err != nil {
		return nil, err
	}

	store := newSparseFileStorage(cfg.DownloadDir)

	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = cfg.DownloadDir
	tc.DefaultStorage = store
	tc.ListenPort = cfg.ListenPort
	tc.Seed = true
	// FileList torrents are private (BEP 27): peers come from the tracker only.
	tc.NoDHT = true
	tc.DisablePEX = true
	tc.DisableWebtorrent = true
	libLog := cmp.Or(cfg.LibraryLogger, log).With("component", "torrent")
	tc.Slogger = slog.New(newLibraryHandler(libLog.Handler(), log.Handler()))
	if cfg.MaxConns > 0 {
		tc.EstablishedConnsPerTorrent = cfg.MaxConns
	}
	if cfg.DownloadLimit > 0 {
		tc.DownloadRateLimiter = rate.NewLimiter(rate.Limit(cfg.DownloadLimit), 0)
	}
	if cfg.UploadLimit > 0 {
		tc.UploadRateLimiter = rate.NewLimiter(rate.Limit(cfg.UploadLimit), 0)
	}
	if cfg.PeerIDPrefix != "" {
		tc.Bep20 = cfg.PeerIDPrefix
	}
	if cfg.UserAgent != "" {
		tc.HTTPUserAgent = cfg.UserAgent
		tc.ExtendedHandshakeClientVersion = cfg.UserAgent
	}

	cl, err := torrent.NewClient(tc)
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("engine: starting torrent client: %w", err)
	}
	e := &Engine{
		cfg:      cfg,
		log:      log,
		cl:       cl,
		store:    store,
		torrents: map[metainfo.Hash]*active{},
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go e.janitor()
	return e, nil
}

// ListenPort is the BitTorrent port actually bound.
func (e *Engine) ListenPort() int { return e.cl.LocalPort() }

// Open adds the torrent if needed and returns one of its files (index into
// metainfo.Info.UpvertedFiles, which is also Torrent.Files order). The torrent
// stays active until release is called and SeedTime has passed.
func (e *Engine) Open(mi *metainfo.MetaInfo, fileIndex int) (f *torrent.File, release func(), err error) {
	ih := mi.HashInfoBytes()

	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.torrents[ih]
	if a == nil {
		t, err := e.cl.AddTorrent(mi)
		if err != nil {
			return nil, nil, fmt.Errorf("engine: adding torrent: %w", err)
		}
		<-t.GotInfo() // immediate: the metainfo carries the info dictionary
		// idleSince starts now so a torrent that never gets a stream still
		// seeds for SeedTime before it is swept.
		now := time.Now()
		a = &active{t: t, idleSince: now, statusAt: now}
		e.torrents[ih] = a
		e.log.Info("torrent added", "name", t.Name(), "infohash", ih.HexString())
	}
	files := a.t.Files()
	if fileIndex < 0 || fileIndex >= len(files) {
		return nil, nil, fmt.Errorf("engine: file index %d out of range (%d files)", fileIndex, len(files))
	}
	a.streams++

	var once sync.Once
	return files[fileIndex], func() {
		once.Do(func() {
			e.mu.Lock()
			a.streams--
			if a.streams == 0 {
				a.idleSince = time.Now()
			}
			e.mu.Unlock()
		})
	}, nil
}

func (e *Engine) janitor() {
	defer close(e.done)
	tick := time.NewTicker(e.sweepInterval())
	defer tick.Stop()
	status := time.NewTicker(statusInterval)
	defer status.Stop()
	for {
		select {
		case <-e.stop:
			return
		case now := <-tick.C:
			e.sweep(now)
		case now := <-status.C:
			e.logStatus(now)
		}
	}
}

// statusInterval is how often each torrent's transfer state is logged.
const statusInterval = 30 * time.Second

// logStatus logs peers, progress and transfer rates of every torrent: at Info
// while it is streamed (where stalled playback shows up as no peers or no
// download), at Debug while it only seeds.
func (e *Engine) logStatus(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range e.torrents {
		st := a.t.Stats()
		down, up := st.BytesReadUsefulData.Int64(), st.BytesWrittenData.Int64()
		secs := now.Sub(a.statusAt).Seconds()
		downRate, upRate := float64(down-a.statusDownloaded)/secs, float64(up-a.statusUploaded)/secs
		a.statusAt, a.statusDownloaded, a.statusUploaded = now, down, up

		level := slog.LevelDebug
		if a.streams > 0 {
			level = slog.LevelInfo
		}
		if !e.log.Enabled(context.Background(), level) {
			continue
		}
		progress := 100.0
		if size := a.t.Length(); size > 0 {
			progress = 100 * float64(a.t.BytesCompleted()) / float64(size)
		}
		e.log.Log(context.Background(), level, "torrent status",
			"name", a.t.Name(),
			"streams", a.streams,
			"peers", st.ActivePeers,
			"seeders", st.ConnectedSeeders,
			"progress", fmt.Sprintf("%.1f%%", progress),
			"down", media.ReadableSize(int64(downRate))+"/s",
			"up", media.ReadableSize(int64(upRate))+"/s",
			"downloaded", media.ReadableSize(down),
			"uploaded", media.ReadableSize(up))
	}
}

func (e *Engine) sweepInterval() time.Duration {
	return min(max(e.cfg.SeedTime/4, 100*time.Millisecond), 15*time.Second)
}

// sweep drops torrents idle for longer than SeedTime. It holds e.mu for the
// whole drop so Open cannot hand out a torrent that is being closed or have
// its files written while they are deleted.
func (e *Engine) sweep(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ih, a := range e.torrents {
		if a.streams > 0 || now.Sub(a.idleSince) < e.cfg.SeedTime {
			continue
		}
		st := a.t.Stats()
		a.t.Drop()
		delete(e.torrents, ih)
		e.log.Info("torrent removed", "name", a.t.Name(),
			"downloaded", st.BytesReadUsefulData.Int64(), "uploaded", st.BytesWrittenData.Int64())
		if !e.cfg.KeepFiles {
			if err := os.RemoveAll(torrentDir(e.cfg.DownloadDir, ih)); err != nil {
				e.log.Warn("removing torrent data", "err", err)
			}
		}
	}
}

// StopAnnounceTimeout bounds how long Close waits for "stopped" announces.
const StopAnnounceTimeout = 10 * time.Second

// waitStoppedAnnounces polls until the tracker announce queue holds no dropped
// torrent. anacrolix exposes the queue only through its status dump, where a
// dropped torrent still owed an announce is listed with progress "dropped";
// the row goes away once its stopped announce succeeded or failed.
func (e *Engine) waitStoppedAnnounces(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	var buf bytes.Buffer
	for {
		buf.Reset()
		e.cl.WriteStatus(&buf)
		if !bytes.Contains(buf.Bytes(), []byte("dropped")) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type TorrentStats struct {
	Name       string `json:"name"`
	InfoHash   string `json:"infoHash"`
	Size       int64  `json:"size"`
	Completed  int64  `json:"completed"`
	Downloaded int64  `json:"downloaded"`
	Uploaded   int64  `json:"uploaded"`
	Peers      int    `json:"peers"`
	Seeders    int    `json:"seeders"`
	Streams    int    `json:"openStreams"`
}

func (e *Engine) Stats() []TorrentStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]TorrentStats, 0, len(e.torrents))
	for ih, a := range e.torrents {
		st := a.t.Stats()
		out = append(out, TorrentStats{
			Name:       a.t.Name(),
			InfoHash:   ih.HexString(),
			Size:       a.t.Length(),
			Completed:  a.t.BytesCompleted(),
			Downloaded: st.BytesReadUsefulData.Int64(),
			Uploaded:   st.BytesWrittenData.Int64(),
			Peers:      st.ActivePeers,
			Seeders:    st.ConnectedSeeders,
			Streams:    a.streams,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Close drops every torrent, waits (up to StopAnnounceTimeout) for the
// trackers to receive their "stopped" announces with the final transfer
// totals, then shuts the client down.
func (e *Engine) Close() error {
	close(e.stop)
	<-e.done
	e.mu.Lock()
	defer e.mu.Unlock()
	dropped := len(e.torrents)
	for ih, a := range e.torrents {
		a.t.Drop()
		delete(e.torrents, ih)
	}
	// Client.Close closes the tracker clients right after dropping torrents,
	// so the announces Drop queues would never be sent.
	start := time.Now()
	if !e.waitStoppedAnnounces(StopAnnounceTimeout) {
		e.log.Warn("trackers did not confirm all stopped announces before shutdown", "waited", StopAnnounceTimeout)
	} else if dropped > 0 {
		e.log.Info("stopped announces done", "torrents", dropped, "took", time.Since(start).Round(time.Millisecond))
	}
	var errs []error
	errs = append(errs, e.cl.Close()...)
	errs = append(errs, e.store.Close())
	if !e.cfg.KeepFiles {
		errs = append(errs, os.RemoveAll(e.cfg.DownloadDir))
	}
	return errors.Join(errs...)
}
