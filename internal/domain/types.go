package domain

import (
	"context"
	"fmt"
	"time"
)

// CurrentPluginAPIVersion is the supported JS plugin and extractor contract version.
const CurrentPluginAPIVersion = 1

// MediaType classifies catalog items.
type MediaType string

const (
	MediaMovie  MediaType = "movie"
	MediaSeries MediaType = "series"
	MediaAnime  MediaType = "anime"
	MediaOther  MediaType = "other"
)

// ErrorCode defines standard machine-readable plugin error codes.
type ErrorCode string

const (
	ErrParseFailed     ErrorCode = "PARSE_FAILED"
	ErrRateLimited     ErrorCode = "RATE_LIMITED"
	ErrNotFound        ErrorCode = "NOT_FOUND"
	ErrNetwork         ErrorCode = "NETWORK_ERROR"
	ErrInvalidResponse ErrorCode = "INVALID_RESPONSE"
	ErrUnsupportedAPI  ErrorCode = "UNSUPPORTED_API_VERSION"
	ErrTimeout         ErrorCode = "TIMEOUT"
)

// PluginError represents a structured error emitted by a plugin or validator.
type PluginError struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Cause   error     `json:"-"`
}

func (e *PluginError) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *PluginError) Unwrap() error {
	return e.Cause
}

// PluginCapabilities advertises optional endpoints supported by a plugin.
type PluginCapabilities struct {
	Home      bool `json:"home"`
	Subtitles bool `json:"subtitles,omitempty"`
}

// PluginManifest describes a loaded provider plugin.
type PluginManifest struct {
	APIVersion   int                `json:"apiVersion"`
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Version      string             `json:"version"`
	Lang         string             `json:"lang"`
	Categories   []string           `json:"categories"`
	Capabilities PluginCapabilities `json:"capabilities"`
	AllowPrivate bool               `json:"allowPrivate,omitempty"`
}

// ExtractorManifest describes a loaded stream extractor script.
type ExtractorManifest struct {
	APIVersion int    `json:"apiVersion"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
}

// MediaSummary represents an item card in Home or Search results.
type MediaSummary struct {
	ProviderID string    `json:"providerId,omitempty"`
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	MediaType  MediaType `json:"mediaType"`
	Year       int       `json:"year,omitempty"`
	PosterURL  string    `json:"posterUrl,omitempty"`
}

// MediaDetails holds full metadata for a selected item.
type MediaDetails struct {
	ProviderID   string    `json:"providerId,omitempty"`
	ID           string    `json:"id"`
	IMDbID       string    `json:"imdbId,omitempty"`
	TMDBID       int       `json:"tmdbId,omitempty"`
	MALID        int       `json:"malId,omitempty"`
	OriginalLang string    `json:"originalLang,omitempty"`
	Title        string    `json:"title"`
	MediaType    MediaType `json:"mediaType"`
	Year         int       `json:"year,omitempty"`
	PosterURL    string    `json:"posterUrl,omitempty"`
	Synopsis     string    `json:"synopsis,omitempty"`
	Genres       []string  `json:"genres,omitempty"`
}

// Episode represents a playable entry inside a media item.
type Episode struct {
	EpisodeKey string `json:"episodeKey"`
	Title      string `json:"title"`
	SeasonNum  int    `json:"seasonNum,omitempty"`
	EpisodeNum int    `json:"episodeNum,omitempty"`
	Overview   string `json:"overview,omitempty"`
}

// SubtitleTrack describes an external or local subtitle file.
type SubtitleTrack struct {
	URL         string            `json:"url"`
	Lang        string            `json:"lang"`
	Label       string            `json:"label"`
	Source      string            `json:"source,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	LocalPath   string            `json:"localPath,omitempty"`
	ReleaseName string            `json:"releaseName,omitempty"`
	Downloads   int               `json:"downloads,omitempty"`
	FPS         float64           `json:"fps,omitempty"`
	HashMatched bool              `json:"hashMatched,omitempty"`
	MatchScore  int               `json:"matchScore,omitempty"`
}

// StreamSource represents a playable or embeddable stream candidate.
type StreamSource struct {
	URL          string            `json:"url"`
	Quality      int               `json:"quality"`
	QualityLabel string            `json:"qualityLabel,omitempty"`
	Server       string            `json:"server,omitempty"`
	Format       string            `json:"format"` // "mp4" | "hls" | "dash" | "embed" | "torrent"
	Audio        string            `json:"audio,omitempty"`
	Hardsub      bool              `json:"hardsub,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Subtitles    []SubtitleTrack   `json:"subtitles,omitempty"`
	InfoHash     string            `json:"infoHash,omitempty"`
	FileIdx      *int              `json:"fileIdx,omitempty"`
	FileName     string            `json:"fileName,omitempty"`
	Trackers     []string          `json:"trackers,omitempty"`
	Seeders      int               `json:"seeders,omitempty"`
	SeasonNum    int               `json:"seasonNum,omitempty"`
	EpisodeNum   int               `json:"episodeNum,omitempty"`
}

// PageResult wraps paginated slices returned by Home, Search, and Episodes.
type PageResult[T any] struct {
	Items    []T    `json:"items"`
	NextPage string `json:"nextPage,omitempty"`
}

// Provider is the Go contract implemented by sandboxed JS plugins and test mocks.
type Provider interface {
	Manifest() PluginManifest
	GetHome(ctx context.Context, page string) (PageResult[MediaSummary], error)
	Search(ctx context.Context, query string, page string) (PageResult[MediaSummary], error)
	GetDetails(ctx context.Context, mediaID string) (MediaDetails, error)
	GetEpisodes(ctx context.Context, mediaID string, page string) (PageResult[Episode], error)
	GetStreams(ctx context.Context, mediaID string, episodeKey string) ([]StreamSource, error)
}

// Extractor resolves embed or playlist URLs into concrete StreamSources.
type Extractor interface {
	ID() string
	Match(url string) bool
	Extract(ctx context.Context, src StreamSource) ([]StreamSource, error)
}

// SearchGroup captures the per-plugin outcome of a parallel GlobalSearch.
type SearchGroup struct {
	ProviderID   string         `json:"providerId"`
	ProviderName string         `json:"providerName"`
	Items        []MediaSummary `json:"items"`
	NextPage     string         `json:"nextPage,omitempty"`
	Error        *PluginError   `json:"error,omitempty"`
}

// ItemSnapshot stores local metadata in SQLite so Library renders offline.
type ItemSnapshot struct {
	ProviderID string    `json:"providerId"`
	MediaID    string    `json:"mediaId"`
	Title      string    `json:"title"`
	PosterURL  string    `json:"posterUrl,omitempty"`
	Year       int       `json:"year,omitempty"`
	MediaType  MediaType `json:"mediaType"`
	Synopsis   string    `json:"synopsis,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// ProgressEntry stores upsert watch progress per (provider_id, media_id, episode_id).
type ProgressEntry struct {
	ProviderID   string    `json:"providerId"`
	MediaID      string    `json:"mediaId"`
	EpisodeID    string    `json:"episodeId"`
	EpisodeTitle string    `json:"episodeTitle"`
	SeasonNum    int       `json:"seasonNum"`
	EpisodeNum   int       `json:"episodeNum"`
	PositionSec  float64   `json:"positionSec"`
	DurationSec  float64   `json:"durationSec"`
	Completed    bool      `json:"completed"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Item         ItemSnapshot `json:"item"`
}

// HistoryEntry stores an append-only playback session record.
type HistoryEntry struct {
	ID           int64        `json:"id"`
	ProviderID   string       `json:"providerId"`
	MediaID      string       `json:"mediaId"`
	EpisodeID    string       `json:"episodeId"`
	EpisodeTitle string       `json:"episodeTitle"`
	SeasonNum    int          `json:"seasonNum"`
	EpisodeNum   int          `json:"episodeNum"`
	PositionSec  float64      `json:"positionSec"`
	DurationSec  float64      `json:"durationSec"`
	WatchedAt    time.Time    `json:"watchedAt"`
	Item         ItemSnapshot `json:"item"`
}

// WatchlistEntry represents a bookmarked item in SQLite.
type WatchlistEntry struct {
	ProviderID string       `json:"providerId"`
	MediaID    string       `json:"mediaId"`
	Status     string       `json:"status"`
	AddedAt    time.Time    `json:"addedAt"`
	Item       ItemSnapshot `json:"item"`
}

// PlaybackPreference stores per-title sticky stream/audio/subtitle choices for episodic media.
type PlaybackPreference struct {
	ProviderID string    `json:"providerId"`
	MediaID    string    `json:"mediaId"`
	ServerSig  string    `json:"serverSig"`
	ServerRaw  string    `json:"serverRaw"`
	Quality    int       `json:"quality"`
	StreamMode string    `json:"streamMode"` // "direct" | "torrent"
	AudioMode  string    `json:"audioMode"`  // "sub" | "dub"
	AudioLang  string    `json:"audioLang"`
	SubLang    string    `json:"subLang"`
	SubSource  string    `json:"subSource"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// RepoManifest matches the remote repo.json structure.
type RepoManifest struct {
	Name            string               `json:"name"`
	Description     string               `json:"description,omitempty"`
	ManifestVersion int                  `json:"manifestVersion"`
	Plugins         []RepoPluginEntry    `json:"plugins"`
	Extractors      []RepoExtractorEntry `json:"extractors,omitempty"`
}

// RepoPluginEntry describes an installable provider in a repo.json.
type RepoPluginEntry struct {
	APIVersion   int      `json:"apiVersion"`
	Kind         string   `json:"kind,omitempty"` // ""|"js" or "stremio"
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Lang         string   `json:"lang"`
	Categories   []string `json:"categories"`
	Description  string   `json:"description,omitempty"`
	URL          string   `json:"url"`
	SHA256       string   `json:"sha256"`
	AllowPrivate bool     `json:"allowPrivate,omitempty"`
}

// RepoExtractorEntry describes an installable JS extractor in a repo.json.
type RepoExtractorEntry struct {
	APIVersion int    `json:"apiVersion"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	URL        string `json:"url"`
	SHA256     string `json:"sha256"`
}

// RepoRecord stores an added repository in DataDir/repos.json.
type RepoRecord struct {
	URL         string               `json:"url"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Plugins     []RepoPluginEntry    `json:"plugins,omitempty"`
	Extractors  []RepoExtractorEntry `json:"extractors,omitempty"`
	UpdatedAt   time.Time            `json:"updatedAt"`
}

// PluginState tracks disk-backed plugin enablement and provenance in plugins-state.json.
type PluginState struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind,omitempty"` // ""|"js" or "stremio"
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	APIVersion   int       `json:"apiVersion"`
	Categories   []string  `json:"categories,omitempty"`
	Enabled      bool      `json:"enabled"`
	AllowPrivate bool      `json:"allowPrivate"`
	IsLocal      bool      `json:"isLocal"`
	RepoURL      string    `json:"repoUrl,omitempty"`
	SourceURL    string    `json:"sourceUrl,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	FilePath     string    `json:"filePath"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// ExtractorState tracks installed JS extractors on disk.
type ExtractorState struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Version    string    `json:"version"`
	APIVersion int       `json:"apiVersion"`
	Enabled    bool      `json:"enabled"`
	IsLocal    bool      `json:"isLocal"`
	RepoURL    string    `json:"repoUrl,omitempty"`
	SHA256     string    `json:"sha256,omitempty"`
	FilePath   string    `json:"filePath"`
	UpdatedAt  time.Time `json:"updatedAt"`
}
