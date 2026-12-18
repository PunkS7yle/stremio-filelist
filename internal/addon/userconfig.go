package addon

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"

	"github.com/PunkS7yle/stremio-filelist/internal/media"
)

// UserConfig is what the configure form saves. Like Torrentio, it travels in
// the first path segment of the addon URL (/{config}/manifest.json), so each
// Stremio install carries its own settings and Stremio syncs them with the
// addon. Encoded as base64url JSON.
type UserConfig struct {
	// Empty credentials fall back to the ones the addon was started with.
	Username         string   `json:"u,omitempty"`
	Passkey          string   `json:"p,omitempty"`
	MovieCategories  []int    `json:"mc,omitempty"` // empty: server default
	SeriesCategories []int    `json:"sc,omitempty"` // empty: server default
	FreeleechOnly    bool     `json:"fl,omitempty"`
	Exclude          []string `json:"x,omitempty"` // media.FilterTags values
	Sort             string   `json:"s,omitempty"` // SortQuality (default), SortSeeders, SortSize
	MaxStreams       int      `json:"n,omitempty"` // 0: no limit
}

const (
	SortQuality = "quality"
	SortSeeders = "seeders"
	SortSize    = "size"
)

// DefaultUserConfig applies to the plain /manifest.json install and pre-fills
// the configure form.
var DefaultUserConfig = UserConfig{Exclude: []string{"CAM", "3D"}, Sort: SortQuality}

func (c UserConfig) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func DecodeUserConfig(s string) (UserConfig, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return UserConfig{}, errors.New("config is not base64url")
	}
	var c UserConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return UserConfig{}, errors.New("config is not valid JSON")
	}
	switch c.Sort {
	case "", SortQuality, SortSeeders, SortSize:
	default:
		return UserConfig{}, errors.New("unknown sort order")
	}
	for _, tag := range c.Exclude {
		if !slices.Contains(media.FilterTags, tag) {
			return UserConfig{}, errors.New("unknown exclude tag")
		}
	}
	return c, nil
}

// requestConfig is the user config of a request plus the raw path segment it
// came from ("" for unconfigured URLs), so generated links keep it.
type requestConfig struct {
	UserConfig
	segment string
}

type configKey struct{}

func configFrom(ctx context.Context) requestConfig {
	if rc, ok := ctx.Value(configKey{}).(requestConfig); ok {
		return rc
	}
	return requestConfig{UserConfig: DefaultUserConfig}
}

// prefix is the path prefix that keeps the request's config in links.
func (rc requestConfig) prefix() string {
	if rc.segment == "" {
		return ""
	}
	return "/" + rc.segment
}

func (rc requestConfig) sort() string { return cmp.Or(rc.Sort, SortQuality) }
