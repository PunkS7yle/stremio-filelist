package engine

import (
	"context"
	"log/slog"
	"reflect"
	"regexp"
	"strings"

	"github.com/anacrolix/torrent/tracker"
)

// libraryHandler sits between anacrolix/torrent and its log handler.
//
// The library logs tracker announce results at Debug, so a tracker refusing
// the client (FileList's whitelist, a wrong passkey) left no trace at the
// default level. Announce results go to the engine log instead: failures as
// Warn, successes as Info with the swarm counts the tracker reported.
//
// FileList announce URLs carry the passkey, so every URL in a string value
// is cut down to its scheme and host before anything is written.
type libraryHandler struct {
	lib    slog.Handler // the library's own records
	engine slog.Handler // announce results
	// Attributes the library attached with Logger.With, kept for announce
	// results: the tracker URL and the torrent group.
	attrs []slog.Attr
}

func newLibraryHandler(lib, engine slog.Handler) *libraryHandler {
	return &libraryHandler{lib: lib, engine: engine}
}

// Enabled lets Debug through even when the library handler drops it: the
// announce result is only recognisable in Handle.
func (h *libraryHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelDebug || h.lib.Enabled(ctx, l)
}

func (h *libraryHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "announced" {
		return h.announced(ctx, r)
	}
	if !h.lib.Enabled(ctx, r.Level) {
		return nil
	}
	out := slog.NewRecord(r.Time, r.Level, redactURLs(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return h.lib.Handle(ctx, out)
}

func (h *libraryHandler) announced(ctx context.Context, r slog.Record) error {
	var (
		resp    tracker.AnnounceResponse
		annErr  error
		torrent slog.Attr
		url     string
	)
	r.Attrs(func(a slog.Attr) bool {
		switch v := a.Value.Resolve().Any(); a.Key {
		case "resp":
			resp, _ = v.(tracker.AnnounceResponse)
		case "err":
			annErr, _ = v.(error)
		}
		return true
	})
	for _, a := range h.attrs {
		switch a.Key {
		case "url":
			url = stringValue(a.Value)
		case "torrent":
			torrent = a
		}
	}
	level, msg := slog.LevelInfo, "tracker announced"
	if annErr != nil {
		level, msg = slog.LevelWarn, "tracker announce failed"
	}
	if !h.engine.Enabled(ctx, level) {
		return nil
	}
	out := slog.NewRecord(r.Time, level, msg, r.PC)
	if torrent.Key != "" {
		out.AddAttrs(torrent)
	}
	out.AddAttrs(slog.String("tracker", redactURLs(url)))
	if annErr != nil {
		out.AddAttrs(slog.String("err", redactURLs(annErr.Error())))
	} else {
		out.AddAttrs(
			slog.Int("seeders", int(resp.Seeders)),
			slog.Int("leechers", int(resp.Leechers)),
			slog.Int("peers", len(resp.Peers)))
	}
	return h.engine.Handle(ctx, out)
}

func (h *libraryHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	redacted := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		redacted[i] = redactAttr(a)
	}
	return &libraryHandler{
		lib:    h.lib.WithAttrs(redacted),
		engine: h.engine,
		attrs:  append(h.attrs[:len(h.attrs):len(h.attrs)], redacted...),
	}
}

// WithGroup is not used by the library; the announce attributes looked up
// above would then sit inside the group, which only costs their extraction.
func (h *libraryHandler) WithGroup(name string) slog.Handler {
	return &libraryHandler{lib: h.lib.WithGroup(name), engine: h.engine, attrs: h.attrs}
}

// urlPath matches the part of a URL after its host: path, query, fragment.
var urlPath = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/?#\s"']+)[^\s"']*`)

// redactURLs keeps only scheme and host of every URL in s.
func redactURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return urlPath.ReplaceAllString(s, "$1")
}

// stringValue returns string-like values (string kinds, named string types
// such as the library's tracker URL key, errors) as text, others as "".
func stringValue(v slog.Value) string {
	v = v.Resolve()
	if v.Kind() == slog.KindString {
		return v.String()
	}
	if v.Kind() != slog.KindAny {
		return ""
	}
	switch x := v.Any().(type) {
	case error:
		return x.Error()
	default:
		if rv := reflect.ValueOf(x); rv.Kind() == reflect.String {
			return rv.String()
		}
	}
	return ""
}

func redactAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, g := range group {
			out[i] = redactAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	}
	if s := stringValue(v); strings.Contains(s, "://") {
		return slog.String(a.Key, redactURLs(s))
	}
	return slog.Attr{Key: a.Key, Value: v}
}
