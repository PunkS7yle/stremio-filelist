// Package media holds the release-name heuristics used to pick and label streams:
// file kinds, quality guesses and season/episode matching.
package media

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var videoTypes = map[string]string{
	".mkv":  "video/x-matroska",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".avi":  "video/x-msvideo",
	".mov":  "video/quicktime",
	".wmv":  "video/x-ms-wmv",
	".flv":  "video/x-flv",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
}

var subtitleTypes = map[string]string{
	".srt": "application/x-subrip",
	".vtt": "text/vtt",
	".ass": "text/x-ssa",
	".ssa": "text/x-ssa",
	".sub": "text/plain",
	".smi": "application/smil",
}

func ext(name string) string { return strings.ToLower(path.Ext(name)) }

func IsVideo(name string) bool { _, ok := videoTypes[ext(name)]; return ok }

func IsSubtitle(name string) bool { _, ok := subtitleTypes[ext(name)]; return ok }

// WebReady reports whether browsers can play the container without Stremio's
// streaming server remuxing it.
func WebReady(name string) bool {
	switch ext(name) {
	case ".mp4", ".m4v", ".webm":
		return true
	}
	return false
}

func ContentType(name string) string {
	e := ext(name)
	if t, ok := videoTypes[e]; ok {
		return t
	}
	if t, ok := subtitleTypes[e]; ok {
		return t
	}
	return "application/octet-stream"
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func tokens(name string) []string {
	return strings.Fields(nonAlnum.ReplaceAllString(strings.ToLower(name), " "))
}

// Quality is a display label plus a sort score (higher is better) and the
// filterable tags found (a subset of FilterTags; always one resolution tag).
type Quality struct {
	Label string
	Score int
	Tags  []string
}

// Tags a stream can be excluded by, in display order.
var FilterTags = []string{"4K", "1080p", "720p", "SD", TagUnknownRes, "HDR", "Dolby Vision", "HEVC", "CAM", "3D"}

const TagUnknownRes = "Unknown resolution"

// GuessQuality derives resolution, HDR flavour and source from a release name.
func GuessQuality(name string) Quality {
	if IsVideo(name) {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	t := tokens(name)
	has := func(words ...string) bool {
		for _, w := range words {
			if slices.Contains(t, w) {
				return true
			}
		}
		return false
	}

	var parts []string
	score := 0
	switch {
	case has("2160p", "4k", "uhd"):
		parts, score = append(parts, "4K"), score+3000
	case has("1080p", "1080i"):
		parts, score = append(parts, "1080p"), score+2000
	case has("720p"):
		parts, score = append(parts, "720p"), score+1000
	case has("576p", "480p"):
		parts, score = append(parts, "SD"), score+500
	}
	tags := slices.Clone(parts)
	if len(tags) == 0 {
		tags = append(tags, TagUnknownRes)
	}

	switch {
	case has("dovi", "dv") || has("dolby") && has("vision"):
		parts, score = append(parts, "Dolby Vision"), score+20
		tags = append(tags, "Dolby Vision")
	case has("hdr", "hdr10", "hdr10plus"):
		parts, score = append(parts, "HDR"), score+10
		tags = append(tags, "HDR")
	}
	if has("x265", "h265", "hevc") {
		tags = append(tags, "HEVC")
	}

	switch {
	case has("bluray", "bdrip", "brrip", "bdremux") || has("blu") && has("ray"):
		parts, score = append(parts, "BluRay"), score+500
		if has("remux", "bdremux") {
			parts, score = append(parts, "Remux"), score+100
		}
	case has("webrip", "webdl", "web"):
		parts, score = append(parts, "WEB"), score+400
	case has("dvdrip"):
		parts, score = append(parts, "DVD"), score+300
	case has("hdtv"):
		parts, score = append(parts, "HDTV"), score+200
	case has("cam", "camrip", "hdcam", "ts", "hdts", "telesync", "tc", "hdtc", "telecine"):
		parts, score = append(parts, "CAM"), score-5000
		tags = append(tags, "CAM")
	}

	if has("3d") {
		parts, score = append(parts, "3D"), score-1
		tags = append(tags, "3D")
	}
	if len(parts) == 0 {
		return Quality{Label: "Unknown", Score: -10000, Tags: tags}
	}
	return Quality{Label: strings.Join(parts, " "), Score: score, Tags: tags}
}

// Episodes is what a release name says about the episodes it contains.
type Episodes struct {
	Complete bool  // "complete" with no season marker
	Seasons  []int // season packs
	Season   int   // single episode (Season and Episode both > 0)
	Episode  int
}

var (
	reSxE        = regexp.MustCompile(`\bs(\d{1,2}) ?e(\d{1,3})`)
	reNxN        = regexp.MustCompile(`\b(\d{1,2})x(\d{1,3})\b`)
	reSeason     = regexp.MustCompile(`\bs(\d{1,2})\b`)
	reSeasonWord = regexp.MustCompile(`\bseason (\d{1,2})\b`)
)

func ParseEpisodes(name string) Episodes {
	s := strings.Join(tokens(name), " ")
	if m := reSxE.FindStringSubmatch(s); m != nil {
		return Episodes{Season: atoi(m[1]), Episode: atoi(m[2])}
	}
	if m := reNxN.FindStringSubmatch(s); m != nil {
		return Episodes{Season: atoi(m[1]), Episode: atoi(m[2])}
	}
	var seasons []int
	for _, re := range []*regexp.Regexp{reSeason, reSeasonWord} {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			seasons = append(seasons, atoi(m[1]))
		}
	}
	if len(seasons) > 1 { // S01-S05 style range
		lo, hi := slices.Min(seasons), slices.Max(seasons)
		seasons = seasons[:0]
		for n := lo; n <= hi; n++ {
			seasons = append(seasons, n)
		}
	}
	if len(seasons) > 0 {
		return Episodes{Seasons: seasons}
	}
	return Episodes{Complete: strings.Contains(s, "complete")}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func (e Episodes) unknown() bool {
	return !e.Complete && len(e.Seasons) == 0 && e.Season == 0
}

// TorrentMayContain reports whether a torrent name can hold the episode. Names
// without any season marker are kept: the IMDb search already scoped them to
// the show, so they are usually full-series packs and the file list decides.
func TorrentMayContain(name string, season, episode int) bool {
	e := ParseEpisodes(name)
	switch {
	case e.Complete, e.unknown(), slices.Contains(e.Seasons, season):
		return true
	case e.Season == season && e.Episode == episode:
		return true
	}
	return season == 0 && strings.Contains(strings.ToLower(name), "special")
}

// FileIsEpisode reports whether a file inside a torrent is the episode.
func FileIsEpisode(filePath string, season, episode int) bool {
	if season == 0 {
		return true
	}
	e := ParseEpisodes(path.Base(filePath))
	return e.Season == season && e.Episode == episode
}

// SubtitleLang guesses a Stremio (ISO 639-2) language code from a subtitle
// file name, falling back to the file name itself.
func SubtitleLang(name string) string {
	base := path.Base(name)
	t := tokens(strings.TrimSuffix(base, path.Ext(base)))
	for i := len(t) - 1; i >= 0 && i >= len(t)-3; i-- {
		switch t[i] {
		case "ro", "rum", "ron", "romanian", "romana":
			return "rum"
		case "en", "eng", "english":
			return "eng"
		case "hu", "hun", "hungarian":
			return "hun"
		case "fr", "fre", "fra", "french":
			return "fre"
		case "de", "ger", "deu", "german":
			return "ger"
		case "es", "spa", "spanish":
			return "spa"
		case "it", "ita", "italian":
			return "ita"
		}
	}
	return base
}

func ReadableSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(n)/float64(div), "KMGTP"[exp])
}
