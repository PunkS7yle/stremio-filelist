// Command stremio-filelist is a local Stremio addon that finds streams on
// FileList.io by IMDb ID and plays them through an embedded torrent client.
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PunkS7yle/stremio-filelist/internal/addon"
	"github.com/PunkS7yle/stremio-filelist/internal/engine"
	"github.com/PunkS7yle/stremio-filelist/internal/filelist"
	"github.com/PunkS7yle/stremio-filelist/internal/lancert"
)

func main() {
	args := os.Args[1:]
	var err error
	if len(args) > 0 && args[0] == "service" {
		err = serviceCommand(args[1:])
	} else {
		// runMain runs as a Windows service when started by the service manager.
		err = runMain(args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type config struct {
	addr          string
	publicURL     string
	username      string
	passkey       string
	dataDir       string
	keepFiles     bool
	seedTime      time.Duration
	torrentPort   int
	downloadLimit int64
	uploadLimit   int64
	maxConns      int
	readahead     int64
	movieCats     []int
	seriesCats    []int
	httpsAddr     string
	lanIP         string
	maxTorrents   int
	searchTTL     time.Duration
	peerIDPrefix  string
	userAgent     string
	logLevel      slog.Level
	logFile       string
}

// run serves until ctx is cancelled or the process is interrupted, then shuts
// down cleanly: HTTP first, then the torrent engine, which tells the trackers
// it is leaving.
func run(ctx context.Context, args []string) (err error) {
	cfg, err := loadConfig(args)
	if err != nil {
		return err
	}
	// A log file lets a service or scheduler run the binary directly instead
	// of through a shell that redirects its output.
	var out io.Writer = os.Stderr
	if cfg.logFile != "" {
		f, err := os.OpenFile(cfg.logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: cfg.logLevel}))
	torrentLog := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: max(cfg.logLevel, slog.LevelWarn)}))
	if cfg.logLevel <= slog.LevelDebug {
		torrentLog = log
	}
	defer func() {
		if err != nil {
			log.Error("exiting", "err", err)
		}
	}()

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// HTTPS on the LAN is what other devices (TV, phone) need: Stremio only
	// accepts plain HTTP addons on 127.0.0.1.
	var lanURL string
	var tlsConfig *tls.Config
	if cfg.httpsAddr != "" {
		ip := net.ParseIP(cfg.lanIP)
		if ip == nil {
			if ip, err = lancert.LANIP(); err != nil {
				return fmt.Errorf("%w (set -lan-ip)", err)
			}
		}
		_, port, err := net.SplitHostPort(cfg.httpsAddr)
		if err != nil {
			return fmt.Errorf("-https-addr: %w", err)
		}
		certs, err := lancert.NewProvider(ctx, lancert.KeysURL, log)
		if err != nil {
			return err
		}
		go certs.Refresh(ctx, 24*time.Hour)
		tlsConfig = &tls.Config{GetCertificate: certs.GetCertificate}
		lanURL = "https://" + net.JoinHostPort(lancert.Hostname(ip), port)
	}

	eng, err := engine.New(engine.Config{
		DownloadDir:   filepath.Join(cfg.dataDir, "downloads"),
		ListenPort:    cfg.torrentPort,
		KeepFiles:     cfg.keepFiles,
		SeedTime:      cfg.seedTime,
		DownloadLimit: cfg.downloadLimit,
		UploadLimit:   cfg.uploadLimit,
		MaxConns:      cfg.maxConns,
		PeerIDPrefix:  cfg.peerIDPrefix,
		UserAgent:     cfg.userAgent,
		Logger:        log,
		LibraryLogger: torrentLog,
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := eng.Close(); err != nil {
			log.Warn("closing torrent engine", "err", err)
		}
	}()

	handler := addon.New(addon.Config{
		MovieCategories:  cfg.movieCats,
		SeriesCategories: cfg.seriesCats,
		MaxTorrents:      cfg.maxTorrents,
		PublicURL:        cfg.publicURL,
		Readahead:        cfg.readahead,
		LANURL:           lanURL,
	}, filelist.Options{
		Username:  cfg.username,
		Passkey:   cfg.passkey,
		CacheDir:  filepath.Join(cfg.dataDir, "torrents"),
		SearchTTL: cfg.searchTTL,
	}, eng, log).Handler()

	ln, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return err
	}
	// net/http reports TLS handshake failures and similar connection errors
	// only through ErrorLog.
	errorLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	servers := []*http.Server{{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog}}
	errc := make(chan error, 2)
	go func() { errc <- servers[0].Serve(plainListener{ln, log}) }()
	if tlsConfig != nil {
		tln, err := net.Listen("tcp", cfg.httpsAddr)
		if err != nil {
			ln.Close()
			return err
		}
		srv := &http.Server{Handler: handler, TLSConfig: tlsConfig, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog}
		servers = append(servers, srv)
		go func() { errc <- srv.ServeTLS(tln, "", "") }()
	}

	log.Info("addon ready",
		"version", addon.Version,
		"configure", "http://"+ln.Addr().String()+"/configure",
		"lan", cmp.Or(lanURL, "off (-https-addr)"),
		"torrentPort", eng.ListenPort(),
		"dataDir", cfg.dataDir)
	if cfg.username == "" || cfg.passkey == "" {
		log.Info("no FileList credentials configured: each install must enter them in the configure form")
	}

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	// Players keep stream connections open indefinitely: give short requests
	// a moment, then cut the rest.
	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(shutCtx); errors.Is(err, context.DeadlineExceeded) {
			srv.Close()
		} else if err != nil {
			return err
		}
	}
	return nil
}

// plainListener warns about TLS handshakes on the plain HTTP listener. A
// client that turned http://127.0.0.1 into https:// (as Stremio does with
// stremio:// links) otherwise fails without a trace in the log: net/http
// answers 400 and logs nothing.
type plainListener struct {
	net.Listener
	log *slog.Logger
}

func (l plainListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &plainConn{Conn: c, log: l.log}, nil
}

type plainConn struct {
	net.Conn
	log     *slog.Logger
	checked bool
}

func (c *plainConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if !c.checked && n > 0 {
		c.checked = true
		if b[0] == 0x16 { // TLS handshake record
			c.log.Warn("HTTPS request on the plain HTTP port; the addon URL must start with http://", "remote", c.RemoteAddr())
		}
	}
	return n, err
}

// minSeedTime is the shortest seeding window allowed after a torrent's last
// stream closes, so every torrent seeds at least this long.
const minSeedTime = 3 * time.Hour

// loadConfig reads flags; every flag defaults to an environment variable,
// which may also come from a .env file in the working directory.
func loadConfig(args []string) (config, error) {
	if err := loadDotEnv(".env"); err != nil {
		return config{}, err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}

	fs := flag.NewFlagSet("stremio-filelist", flag.ContinueOnError)
	opt := func(name, env, def, usage string) *string {
		if v, ok := os.LookupEnv(env); ok {
			def = v
		}
		return fs.String(name, def, usage+" [$"+env+"]")
	}
	var (
		addr          = opt("addr", "ADDR", "127.0.0.1:58830", "HTTP listen address of the addon")
		publicURL     = opt("public-url", "PUBLIC_URL", "", "base URL put in stream links (default: the Host Stremio used)")
		username      = opt("username", "FILELIST_USERNAME", "", "FileList username used when an install's config has none")
		passkey       = opt("passkey", "FILELIST_PASSKEY", "", "FileList passkey (filelist.io/my.php) used when an install's config has none")
		dataDir       = opt("data-dir", "DATA_DIR", filepath.Join(cacheDir, "stremio-filelist"), "directory for .torrent cache and downloads")
		keepFiles     = opt("keep-files", "KEEP_FILES", "false", "keep downloaded data after a torrent is removed")
		seedTime      = opt("seed-time", "SEED_TIME", minSeedTime.String(), "keep seeding this long after the last stream closes (at least "+minSeedTime.String()+")")
		torrentPort   = opt("torrent-port", "TORRENT_PORT", "42069", "BitTorrent listen port (0 = random)")
		downloadLimit = opt("download-limit", "DOWNLOAD_LIMIT", "0", "download rate limit per second, e.g. 20MB (0 = unlimited)")
		uploadLimit   = opt("upload-limit", "UPLOAD_LIMIT", "0", "upload rate limit per second, e.g. 2MB (0 = unlimited)")
		maxConns      = opt("max-conns", "MAX_CONNS", "50", "peer connections per torrent")
		readahead     = opt("readahead", "READAHEAD", "32MB", "bytes prioritised ahead of the playback position")
		movieCats     = opt("movie-categories", "MOVIE_CATEGORIES", joinInts(filelist.MovieCategories), "FileList category IDs searched for movies")
		seriesCats    = opt("series-categories", "SERIES_CATEGORIES", joinInts(filelist.SeriesCategories), "FileList category IDs searched for series")
		httpsAddr     = opt("https-addr", "HTTPS_ADDR", "", "also serve HTTPS on this address for TVs and phones, e.g. 0.0.0.0:58831")
		lanIP         = opt("lan-ip", "LAN_IP", "", "LAN IPv4 address other devices use (default: detected)")
		maxTorrents   = opt("max-torrents", "MAX_TORRENTS", "30", "best-seeded results whose file list is inspected per request")
		searchTTL     = opt("search-ttl", "SEARCH_TTL", "30m", "reuse FileList search results this long (API limit: 150 calls/hour)")
		peerIDPrefix  = opt("peer-id-prefix", "TORRENT_PEER_ID_PREFIX", "", "BEP 20 peer ID prefix announced to trackers (default: anacrolix)")
		userAgent     = opt("user-agent", "TORRENT_USER_AGENT", "", "HTTP User-Agent for tracker announces and client version for peers (default: anacrolix)")
		logLevel      = opt("log-level", "LOG_LEVEL", "info", "debug, info, warn or error")
		logFile       = opt("log-file", "LOG_FILE", "", "append logs to this file instead of stderr")
	)
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	var errs []error
	check := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("-%s: %w", name, err))
		}
	}
	cfg := config{
		addr:         *addr,
		publicURL:    strings.TrimRight(*publicURL, "/"),
		username:     strings.TrimSpace(*username),
		passkey:      strings.TrimSpace(*passkey),
		dataDir:      *dataDir,
		httpsAddr:    *httpsAddr,
		logFile:      *logFile,
		lanIP:        *lanIP,
		peerIDPrefix: *peerIDPrefix,
		userAgent:    *userAgent,
	}
	cfg.keepFiles, err = strconv.ParseBool(*keepFiles)
	check("keep-files", err)
	cfg.seedTime, err = time.ParseDuration(*seedTime)
	if err == nil && cfg.seedTime < minSeedTime {
		err = fmt.Errorf("%s is below the minimum of %s", cfg.seedTime, minSeedTime)
	}
	check("seed-time", err)
	cfg.searchTTL, err = time.ParseDuration(*searchTTL)
	check("search-ttl", err)
	cfg.torrentPort, err = strconv.Atoi(*torrentPort)
	check("torrent-port", err)
	cfg.maxConns, err = strconv.Atoi(*maxConns)
	check("max-conns", err)
	cfg.maxTorrents, err = strconv.Atoi(*maxTorrents)
	check("max-torrents", err)
	cfg.downloadLimit, err = parseSize(*downloadLimit)
	check("download-limit", err)
	cfg.uploadLimit, err = parseSize(*uploadLimit)
	check("upload-limit", err)
	cfg.readahead, err = parseSize(*readahead)
	check("readahead", err)
	cfg.movieCats, err = parseInts(*movieCats)
	check("movie-categories", err)
	cfg.seriesCats, err = parseInts(*seriesCats)
	check("series-categories", err)
	check("log-level", cfg.logLevel.UnmarshalText([]byte(*logLevel)))
	if cfg.lanIP != "" && net.ParseIP(cfg.lanIP).To4() == nil {
		errs = append(errs, errors.New("-lan-ip: not an IPv4 address"))
	}
	if len(cfg.peerIDPrefix) > 20 {
		errs = append(errs, errors.New("-peer-id-prefix: longer than a 20-byte peer ID"))
	}
	return cfg, errors.Join(errs...)
}

// loadDotEnv sets KEY=VALUE lines from path for keys not already in the
// environment. A missing file is not an error.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s:%d: expected KEY=VALUE", path, n)
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, v)
		}
	}
	return sc.Err()
}

// parseSize reads a byte count such as "512KB", "20MB", "1.5GiB" or "0".
// Units are binary (1KB = 1024 bytes).
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"GIB", 1 << 30}, {"MIB", 1 << 20}, {"KIB", 1 << 10}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), u.mult
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return int64(f * float64(mult)), nil
}

func parseInts(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}
