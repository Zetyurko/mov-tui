package torrent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	analog "github.com/anacrolix/log"
	"github.com/anacrolix/missinggo/v2/filecache"
	bt "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/storage"
	"github.com/Zetyurko/mov-tui/internal/domain"
	"golang.org/x/time/rate"
)

const (
	// DefaultMaxCacheBytes caps rolling piece disk usage at 1 GiB by default.
	DefaultMaxCacheBytes int64 = 1024 * 1024 * 1024
	// DefaultMetadataTimeout bounds waiting for torrent info dictionary from peers/DHT.
	DefaultMetadataTimeout = 30 * time.Second
	defaultReadaheadBytes  = int64(32 * 1024 * 1024)
	minReadaheadBytes      = int64(1 * 1024 * 1024)
	sessionDirPrefix       = "sess-"
)

var defaultPublicTrackers = []string{
	"udp://tracker.opentrackr.org:1337",
	"udp://tracker.torrent.eu.org:451",
	"udp://exodus.desync.com:6969",
	"udp://open.demonii.com:1337",
	"udp://open.tracker.cl:1337",
	"udp://tracker.dler.org:6969",
	"udp://explodie.org:6969",
	"udp://tracker.bittor.pw:1337",
	"udp://tracker.qu.ax:6969",
	"udp://tracker.nyaa.vc:6969",
	"udp://tracker.ducks.party:1984",
	"udp://tracker.peerfect.org:6969",
}

// Config configures the pure-Go Torrent-to-HTTP streaming engine.
type Config struct {
	CacheDir             string
	MaxCacheBytes        int64
	MaxUploadBytesPerSec int64
	MetadataTimeout      time.Duration
	DisableDHT           bool
	Trackers             []string // optional override/extra trackers; nil uses defaultPublicTrackers
	StaticPeers          []string // optional peer host:port hints (primarily for deterministic tests)
}

// Stats captures live metrics for an active torrent stream session.
type Stats struct {
	InfoHash        string
	FileName        string
	FileSize        int64
	BytesCompleted  int64
	ActivePeers     int
	ConnectedPeers  int
	CacheUsedBytes  int64
	CacheLimitBytes int64
}

// Progress captures live startup stages before mpv begins playback.
type Progress struct {
	Stage          string // "connecting" | "metadata" | "ready"
	Elapsed        time.Duration
	FileName       string
	FileSize       int64
	BytesCompleted int64
	ActivePeers    int
	ConnectedPeers int
	TotalPeers     int
}

// Engine manages ephemeral Torrent-to-HTTP streaming sessions and disk cache hygiene.
type Engine struct {
	mu     sync.Mutex
	cfg    Config
	active *Session
	closed bool
}

// Session represents one active torrent stream exposed over a localhost HTTP Range server.
type Session struct {
	engine     *Engine
	cacheDir   string
	fc         *filecache.Cache
	maxCache   int64
	client     *bt.Client
	torrent    *bt.Torrent
	file       *bt.File
	server     *http.Server
	listener   net.Listener
	streamURL  string
	cancelSess context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

// NewEngine creates a Torrent-to-HTTP Engine rooted at cfg.CacheDir.
func NewEngine(cfg Config) *Engine {
	if strings.TrimSpace(cfg.CacheDir) == "" {
		cfg.CacheDir = filepath.Join(os.TempDir(), "mov-tui-torrent")
	}
	if cfg.MaxCacheBytes <= 0 {
		cfg.MaxCacheBytes = DefaultMaxCacheBytes
	}
	if cfg.MetadataTimeout <= 0 {
		cfg.MetadataTimeout = DefaultMetadataTimeout
	}
	return &Engine{cfg: cfg}
}

// IsValidInfoHash reports whether s is a well-formed BitTorrent v1 infoHash (40 hex or 32 base32 chars).
func IsValidInfoHash(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) == 40 {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	if len(s) == 32 {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '2' && c <= '7')) {
				return false
			}
		}
		return true
	}
	return false
}

// ExtractInfoHash returns a normalized lowercase 40-char hex or 32-char base32 BitTorrent v1 infoHash
// from src.InfoHash or src.URL (magnet:?xt=urn:btih:...), or "" if unavailable/invalid.
func ExtractInfoHash(src domain.StreamSource) string {
	ih := strings.TrimSpace(src.InfoHash)
	if IsValidInfoHash(ih) {
		return strings.ToLower(ih)
	}
	rawURL := strings.TrimSpace(src.URL)
	if !strings.HasPrefix(strings.ToLower(rawURL), "magnet:") {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	for _, xt := range u.Query()["xt"] {
		lower := strings.ToLower(strings.TrimSpace(xt))
		if rest, ok := strings.CutPrefix(lower, "urn:btih:"); ok {
			rest = strings.TrimSpace(rest)
			if IsValidInfoHash(rest) {
				return rest
			}
		}
	}
	return ""
}

// IsTorrentSource reports whether src represents a magnet or infoHash stream requiring the torrent engine.
func IsTorrentSource(src domain.StreamSource) bool {
	if strings.EqualFold(strings.TrimSpace(src.Format), "torrent") {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(src.URL)), "magnet:") {
		return true
	}
	return IsValidInfoHash(src.InfoHash)
}

// BuildMagnetURI constructs a canonical BitTorrent v1 magnet URI from an infoHash, display name, and trackers.
func BuildMagnetURI(infoHash, displayName string, trackers []string) string {
	ih := strings.TrimSpace(infoHash)
	var b strings.Builder
	b.WriteString("magnet:?xt=urn:btih:")
	b.WriteString(url.QueryEscape(ih))
	if dn := strings.TrimSpace(displayName); dn != "" {
		b.WriteString("&dn=")
		b.WriteString(url.QueryEscape(dn))
	}
	seen := make(map[string]struct{}, len(trackers))
	for _, tr := range trackers {
		tr = strings.TrimSpace(tr)
		if tr == "" {
			continue
		}
		if _, dup := seen[tr]; dup {
			continue
		}
		seen[tr] = struct{}{}
		b.WriteString("&tr=")
		b.WriteString(url.QueryEscape(tr))
	}
	return b.String()
}

// SweepStale deletes leftover session cache directories from previous interrupted runs.
func (e *Engine) SweepStale() error {
	if e == nil {
		return nil
	}
	root := strings.TrimSpace(e.cfg.CacheDir)
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var firstErr error
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), sessionDirPrefix) {
			continue
		}
		target := filepath.Join(root, ent.Name())
		e.mu.Lock()
		inUse := e.active != nil && filepath.Clean(e.active.cacheDir) == filepath.Clean(target)
		e.mu.Unlock()
		if inUse {
			continue
		}
		if err := removeDirWithRetry(target); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ActiveStats returns metrics for the currently running session, if any.
func (e *Engine) ActiveStats() (Stats, bool) {
	if e == nil {
		return Stats{}, false
	}
	e.mu.Lock()
	sess := e.active
	e.mu.Unlock()
	if sess == nil {
		return Stats{}, false
	}
	return sess.Stats(), true
}

// Close stops any active torrent session and removes temporary cache directories.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	e.closed = true
	sess := e.active
	e.active = nil
	e.mu.Unlock()

	var firstErr error
	if sess != nil {
		firstErr = sess.Close()
	}
	if err := e.SweepStale(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Start opens a Torrent-to-HTTP streaming session for src, closing any previously active session first.
func (e *Engine) Start(ctx context.Context, src domain.StreamSource) (*Session, error) {
	return e.StartWithProgress(ctx, src, nil)
}

// StartWithProgress opens a Torrent-to-HTTP streaming session for src while emitting startup progress stages.
func (e *Engine) StartWithProgress(ctx context.Context, src domain.StreamSource, onProgress func(Progress)) (*Session, error) {
	startTime := time.Now()
	emitProgress := func(p Progress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	if e == nil {
		return nil, errors.New("torrent engine is nil")
	}
	if !IsTorrentSource(src) {
		return nil, errors.New("stream source is not a torrent or magnet URI")
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, errors.New("torrent engine is closed")
	}
	prev := e.active
	e.active = nil
	e.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	if err := os.MkdirAll(e.cfg.CacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create torrent cache root: %w", err)
	}
	sessionDir, err := os.MkdirTemp(e.cfg.CacheDir, sessionDirPrefix+randomHex(4)+"-")
	if err != nil {
		return nil, fmt.Errorf("create torrent session cache dir: %w", err)
	}

	fc, err := filecache.NewCache(sessionDir)
	if err != nil {
		_ = removeDirWithRetry(sessionDir)
		return nil, fmt.Errorf("init torrent filecache: %w", err)
	}
	maxCache := e.cfg.MaxCacheBytes
	if maxCache <= 0 {
		maxCache = DefaultMaxCacheBytes
	}
	fc.SetCapacity(maxCache)
	capFn := func() (int64, bool) {
		return maxCache, true
	}
	capPtr := storage.TorrentCapacity(&capFn)

	tCfg := bt.NewDefaultClientConfig()
	tCfg.DataDir = sessionDir
	tCfg.DefaultStorage = storage.NewResourcePiecesOpts(
		fc.AsResourceProvider(),
		storage.ResourcePiecesOpts{Capacity: capPtr},
	)
	tCfg.ListenPort = 0
	tCfg.NoDefaultPortForwarding = true
	tCfg.Seed = false
	tCfg.DisableWebtorrent = true
	tCfg.NoDHT = e.cfg.DisableDHT
	tCfg.Logger = silentLogger()
	if e.cfg.MaxUploadBytesPerSec > 0 {
		tCfg.UploadRateLimiter = rate.NewLimiter(rate.Limit(e.cfg.MaxUploadBytesPerSec), max(32*1024, int(e.cfg.MaxUploadBytesPerSec)))
	}

	client, err := bt.NewClient(tCfg)
	if err != nil {
		_ = removeDirWithRetry(sessionDir)
		return nil, fmt.Errorf("start torrent client: %w", err)
	}

	spec, err := e.buildTorrentSpec(src)
	if err != nil {
		_ = client.Close()
		_ = removeDirWithRetry(sessionDir)
		return nil, err
	}

	t, _, err := client.AddTorrentSpec(spec)
	if err != nil {
		_ = client.Close()
		_ = removeDirWithRetry(sessionDir)
		return nil, fmt.Errorf("add torrent spec: %w", err)
	}

	emitProgress(Progress{
		Stage:   "connecting",
		Elapsed: time.Since(startTime),
	})

	metaCtx, cancelMeta := context.WithTimeout(ctx, e.cfg.MetadataTimeout)
	defer cancelMeta()
	metaTicker := time.NewTicker(400 * time.Millisecond)
	defer metaTicker.Stop()
waitMetadata:
	for {
		select {
		case <-t.GotInfo():
			break waitMetadata
		case <-metaTicker.C:
			ts := t.Stats()
			emitProgress(Progress{
				Stage:          "metadata",
				Elapsed:        time.Since(startTime),
				ActivePeers:    ts.ActivePeers,
				ConnectedPeers: len(t.PeerConns()),
				TotalPeers:     ts.TotalPeers,
			})
		case <-metaCtx.Done():
			t.Drop()
			_ = client.Close()
			_ = removeDirWithRetry(sessionDir)
			if errors.Is(metaCtx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("timed out after %s waiting for torrent metadata/peers", e.cfg.MetadataTimeout)
			}
			return nil, metaCtx.Err()
		}
	}

	targetFile, err := selectTargetFile(t.Files(), src)
	if err != nil {
		t.Drop()
		_ = client.Close()
		_ = removeDirWithRetry(sessionDir)
		return nil, err
	}

	for _, f := range t.Files() {
		if f != targetFile {
			f.SetPriority(bt.PiecePriorityNone)
		}
	}
	primeInitialPieces(t, targetFile, maxCache)
	tsReady := t.Stats()
	emitProgress(Progress{
		Stage:          "ready",
		Elapsed:        time.Since(startTime),
		FileName:       targetFile.DisplayPath(),
		FileSize:       targetFile.Length(),
		BytesCompleted: targetFile.BytesCompleted(),
		ActivePeers:    tsReady.ActivePeers,
		ConnectedPeers: len(t.PeerConns()),
		TotalPeers:     tsReady.TotalPeers,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Drop()
		_ = client.Close()
		_ = removeDirWithRetry(sessionDir)
		return nil, fmt.Errorf("listen local torrent http server: %w", err)
	}

	sessCtx, cancelSess := context.WithCancel(context.Background())
	readahead := computeReadahead(maxCache, targetFile.Length())
	fileBase := filepath.Base(targetFile.DisplayPath())
	if fileBase == "" || fileBase == "." {
		fileBase = "stream.mkv"
	}
	routePath := "/stream/" + url.PathEscape(fileBase)

	mux := http.NewServeMux()
	mux.HandleFunc(routePath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if ct := detectVideoMIME(fileBase); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Accept-Ranges", "bytes")
		seeker := &lazyTorrentReadSeeker{
			ctx:       r.Context(),
			file:      targetFile,
			readahead: readahead,
		}
		defer seeker.Close()
		http.ServeContent(w, r, fileBase, time.Time{}, seeker)
	})

	srv := &http.Server{
		Handler:           mux,
		BaseContext:       func(net.Listener) context.Context { return sessCtx },
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()

	sess := &Session{
		engine:     e,
		cacheDir:   sessionDir,
		fc:         fc,
		maxCache:   maxCache,
		client:     client,
		torrent:    t,
		file:       targetFile,
		server:     srv,
		listener:   ln,
		streamURL:  fmt.Sprintf("http://%s%s", ln.Addr().String(), routePath),
		cancelSess: cancelSess,
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		_ = sess.Close()
		return nil, errors.New("torrent engine closed during startup")
	}
	e.active = sess
	e.mu.Unlock()
	return sess, nil
}

// URL returns the local HTTP URL exposed for mpv playback.
func (s *Session) URL() string {
	if s == nil {
		return ""
	}
	return s.streamURL
}

// FileName returns the selected video file path inside the torrent.
func (s *Session) FileName() string {
	if s == nil || s.file == nil {
		return ""
	}
	return s.file.DisplayPath()
}

// FileSize returns the byte length of the selected torrent file.
func (s *Session) FileSize() int64 {
	if s == nil || s.file == nil {
		return 0
	}
	return s.file.Length()
}

// Stats returns live peer and cache statistics for the session.
func (s *Session) Stats() Stats {
	if s == nil || s.torrent == nil || s.file == nil {
		return Stats{}
	}
	ts := s.torrent.Stats()
	var fcFilled int64
	if s.fc != nil {
		fcFilled = s.fc.Info().Filled
	}
	return Stats{
		InfoHash:        s.torrent.InfoHash().HexString(),
		FileName:        s.file.DisplayPath(),
		FileSize:        s.file.Length(),
		BytesCompleted:  s.file.BytesCompleted(),
		ActivePeers:     ts.ActivePeers,
		ConnectedPeers:  len(s.torrent.PeerConns()),
		CacheUsedBytes:  fcFilled,
		CacheLimitBytes: s.maxCache,
	}
}

// Close shuts down the local HTTP server, releases torrent handles, and deletes the temporary cache directory.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		var errs []error
		if s.cancelSess != nil {
			s.cancelSess()
		}
		if s.server != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.server.Shutdown(shutCtx)
			cancel()
			_ = s.server.Close()
		}
		if s.torrent != nil {
			s.torrent.Drop()
		}
		if s.client != nil {
			errs = append(errs, s.client.Close()...)
		}
		if s.engine != nil {
			s.engine.mu.Lock()
			if s.engine.active == s {
				s.engine.active = nil
			}
			s.engine.mu.Unlock()
		}
		if s.cacheDir != "" {
			if err := removeDirWithRetry(s.cacheDir); err != nil {
				errs = append(errs, err)
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

func (e *Engine) buildTorrentSpec(src domain.StreamSource) (*bt.TorrentSpec, error) {
	u := strings.TrimSpace(src.URL)
	var spec *bt.TorrentSpec
	var err error
	if strings.HasPrefix(strings.ToLower(u), "magnet:") {
		spec, err = bt.TorrentSpecFromMagnetUri(u)
		if err != nil {
			return nil, fmt.Errorf("parse magnet URI: %w", err)
		}
	} else if IsValidInfoHash(src.InfoHash) {
		mag := BuildMagnetURI(src.InfoHash, src.FileName, src.Trackers)
		spec, err = bt.TorrentSpecFromMagnetUri(mag)
		if err != nil {
			return nil, fmt.Errorf("parse infoHash magnet URI: %w", err)
		}
	} else {
		return nil, errors.New("missing valid magnet URI or infoHash")
	}

	extraTrackers := append([]string(nil), src.Trackers...)
	if e.cfg.Trackers != nil {
		extraTrackers = append(extraTrackers, e.cfg.Trackers...)
	} else {
		extraTrackers = append(extraTrackers, defaultPublicTrackers...)
	}
	spec.Trackers = mergeTrackers(spec.Trackers, extraTrackers)
	if len(e.cfg.StaticPeers) > 0 {
		spec.PeerAddrs = append(spec.PeerAddrs, e.cfg.StaticPeers...)
	}
	return spec, nil
}

// normalizeTrackerURL strips redundant "/announce" or "/" paths from public UDP tracker URLs
// so anacrolix/torrent sends standard 98-byte BEP-15 UDP announces without BEP-41 URLData,
// which some trackers and ISP middleboxes reject. Private UDP trackers with custom paths or
// query parameters (passkeys) and HTTP/HTTPS trackers are preserved unchanged.
func normalizeTrackerURL(raw string) string {
	tr := strings.TrimSpace(raw)
	if tr == "" {
		return ""
	}
	u, err := url.Parse(tr)
	if err != nil {
		return tr
	}
	switch strings.ToLower(u.Scheme) {
	case "udp", "udp4", "udp6":
		if u.RawQuery == "" && (u.Path == "/" || strings.EqualFold(u.Path, "/announce")) {
			u.Path = ""
			return u.String()
		}
	}
	return tr
}

func mergeTrackers(existing [][]string, extra []string) [][]string {
	seen := make(map[string]struct{})
	out := make([][]string, 0, len(existing)+len(extra))
	addTier := func(raw string) {
		tr := normalizeTrackerURL(raw)
		if tr == "" {
			return
		}
		if _, ok := seen[tr]; ok {
			return
		}
		seen[tr] = struct{}{}
		out = append(out, []string{tr})
	}
	for _, tier := range existing {
		for _, tr := range tier {
			addTier(tr)
		}
	}
	for _, tr := range extra {
		addTier(tr)
	}
	return out
}

type fileCandidate struct {
	index int
	path  string
	size  int64
}

func selectTargetFile(files []*bt.File, src domain.StreamSource) (*bt.File, error) {
	if len(files) == 0 {
		return nil, errors.New("torrent contains no files")
	}
	cands := make([]fileCandidate, len(files))
	for i, f := range files {
		cands[i] = fileCandidate{
			index: i,
			path:  f.DisplayPath(),
			size:  f.Length(),
		}
	}
	idx, err := selectBestFileIndex(cands, src.FileIdx, src.FileName, src.SeasonNum, src.EpisodeNum)
	if err != nil {
		return nil, err
	}
	return files[idx], nil
}

func selectBestFileIndex(cands []fileCandidate, fileIdx *int, preferredName string, seasonNum, episodeNum int) (int, error) {
	if len(cands) == 0 {
		return -1, errors.New("torrent contains no files")
	}
	if fileIdx != nil && *fileIdx >= 0 && *fileIdx < len(cands) {
		return *fileIdx, nil
	}
	pref := strings.TrimSpace(preferredName)
	if pref != "" {
		prefBase := strings.ToLower(filepath.Base(pref))
		for _, c := range cands {
			if strings.EqualFold(c.path, pref) || strings.ToLower(filepath.Base(c.path)) == prefBase {
				return c.index, nil
			}
		}
		if prefBase != "" && prefBase != "." {
			for _, c := range cands {
				if strings.Contains(strings.ToLower(filepath.Base(c.path)), prefBase) {
					return c.index, nil
				}
			}
		}
	}

	videoCount := 0
	for _, c := range cands {
		if isLikelyVideoPath(c.path) {
			videoCount++
		}
	}

	if episodeNum > 0 && videoCount > 1 {
		bestEpIdx := -1
		bestEpScore := 0
		bestEpSize := int64(-1)
		for _, c := range cands {
			if !isLikelyVideoPath(c.path) {
				continue
			}
			score := scoreEpisodeFileCandidate(c.path, seasonNum, episodeNum)
			if score > bestEpScore || (score > 0 && score == bestEpScore && c.size > bestEpSize) {
				bestEpIdx = c.index
				bestEpScore = score
				bestEpSize = c.size
			}
		}
		if bestEpIdx >= 0 {
			return bestEpIdx, nil
		}
	}

	bestRegular := -1
	bestRegularSize := int64(-1)
	bestVideo := -1
	bestVideoSize := int64(-1)
	bestAny := 0
	bestAnySize := int64(-1)
	for _, c := range cands {
		if c.size > bestAnySize {
			bestAny = c.index
			bestAnySize = c.size
		}
		if isLikelyVideoPath(c.path) {
			if c.size > bestVideoSize {
				bestVideo = c.index
				bestVideoSize = c.size
			}
			if !isExtraVideoPath(c.path) && c.size > bestRegularSize {
				bestRegular = c.index
				bestRegularSize = c.size
			}
		}
	}
	if bestRegular >= 0 {
		return bestRegular, nil
	}
	if bestVideo >= 0 {
		return bestVideo, nil
	}
	return bestAny, nil
}

var (
	reExtraToken       = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(/\\])(ncop\d*|nced\d*|op\d+[a-z]?|ed\d+[a-z]?|creditless|pv\d*|cm\d*|trailer|menu|preview|sample|teaser|bonus|featurette|ova|sp\d+)(?:$|[\s._\-\]\)/\\])`)
	reExtraDir         = regexp.MustCompile(`(?i)(?:^|[/\\])(extras?|specials?|cds?|scans?|ncop|nced|bonuses)(?:[/\\]|$)`)
	reStripCRC32       = regexp.MustCompile(`\[[0-9a-fA-F]{8}\]`)
	reStripTags        = regexp.MustCompile(`(?i)\b(?:2160p|1440p|1080p|720p|480p|360p|4k|10-?bit|8-?bit|x264|x265|h\.?264|h\.?265|hevc|av1|avc|vp9|aac|flac|opus|eac-?3|ac3|dts|5\.1|2\.0|7\.1)\b`)
	reStripYears       = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)
	reSeasonEp         = regexp.MustCompile(`(?i)(?:s(\d{1,2})e0*(\d{1,4})|(\d{1,2})x0*(\d{1,4}))`)
	reExplicitSeason   = regexp.MustCompile(`(?i)(?:\bs0*(\d{1,2})\b|\bseason\s*0*(\d{1,2})\b|\b(\d{1,2})(?:st|nd|rd|th)\s+season\b)`)
	reDashEp           = regexp.MustCompile(`(?i)\s+-\s+0*(\d{1,4})(?:v\d+)?(?:\s|$|\[|\()`)
	reMarkerEp         = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:ep?|episode)[\s._-]?0*(\d{1,4})(?:v\d+)?(?:$|[\s._\-\]\)])`)
	reStripGroupOrTag  = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)`)
	reStandaloneNumber = regexp.MustCompile(`\b0*(\d{1,4})(?:v\d+)?\b`)
)

func isExtraVideoPath(p string) bool {
	if reExtraDir.MatchString(p) {
		return true
	}
	base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
	return reExtraToken.MatchString(base)
}

func scoreEpisodeFileCandidate(p string, seasonNum, episodeNum int) int {
	if episodeNum <= 0 {
		return 0
	}
	if seasonNum > 0 && isExtraVideoPath(p) {
		return 0
	}
	base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
	norm := reStripCRC32.ReplaceAllString(base, " ")
	norm = reStripTags.ReplaceAllString(norm, " ")
	norm = reStripYears.ReplaceAllString(norm, " ")

	if m := reSeasonEp.FindStringSubmatch(norm); len(m) == 5 {
		var sStr, eStr string
		if m[1] != "" {
			sStr, eStr = m[1], m[2]
		} else {
			sStr, eStr = m[3], m[4]
		}
		parsedS, _ := strconv.Atoi(sStr)
		parsedE, _ := strconv.Atoi(eStr)
		if parsedE != episodeNum {
			return 0
		}
		if seasonNum > 0 {
			if parsedS == seasonNum {
				return 100
			}
			return 0
		}
		return 85
	}

	explicitSeason := -1
	if sm := reExplicitSeason.FindStringSubmatch(norm); len(sm) == 4 {
		for idx := 1; idx <= 3; idx++ {
			if sm[idx] != "" {
				explicitSeason, _ = strconv.Atoi(sm[idx])
				break
			}
		}
	}
	if seasonNum > 0 && explicitSeason > 0 && explicitSeason != seasonNum {
		return 0
	}

	if m := reDashEp.FindStringSubmatch(norm); len(m) >= 2 {
		if parsedE, err := strconv.Atoi(m[1]); err == nil && parsedE == episodeNum {
			return 85
		}
		return 0
	}
	if m := reMarkerEp.FindStringSubmatch(norm); len(m) >= 2 {
		if parsedE, err := strconv.Atoi(m[1]); err == nil && parsedE == episodeNum {
			return 85
		}
		return 0
	}

	stripped := reStripGroupOrTag.ReplaceAllString(norm, " ")
	for _, m := range reStandaloneNumber.FindAllStringSubmatch(stripped, -1) {
		if len(m) < 2 {
			continue
		}
		if parsedE, err := strconv.Atoi(m[1]); err == nil && parsedE == episodeNum {
			return 60
		}
	}
	return 0
}

func isLikelyVideoPath(p string) bool {
	lower := strings.ToLower(strings.TrimSpace(p))
	base := filepath.Base(lower)
	if strings.Contains(base, "sample") && !strings.HasSuffix(base, ".mkv") {
		return false
	}
	switch filepath.Ext(lower) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".webm", ".ts", ".m2ts", ".flv", ".wmv":
		return true
	default:
		return false
	}
}

func detectVideoMIME(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv":
		return "video/x-matroska"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".avi":
		return "video/x-msvideo"
	case ".mov":
		return "video/quicktime"
	case ".ts", ".m2ts":
		return "video/mp2t"
	default:
		if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func primeInitialPieces(t *bt.Torrent, f *bt.File, maxCacheBytes int64) {
	if t == nil || f == nil {
		return
	}
	begin := f.BeginPieceIndex()
	end := f.EndPieceIndex()
	numPieces := t.NumPieces()
	if begin < 0 || begin >= numPieces {
		return
	}
	t.Piece(begin).SetPriority(bt.PiecePriorityHigh)
	const maxPrimeBytes = int64(4 * 1024 * 1024)
	targetPrimeBytes := maxPrimeBytes
	if maxCacheBytes > 0 && maxCacheBytes/4 < targetPrimeBytes {
		targetPrimeBytes = maxCacheBytes / 4
	}
	if targetPrimeBytes >= 512*1024 {
		var pieceLen int64
		if info := t.Info(); info != nil {
			pieceLen = info.PieceLength
		}
		if pieceLen > 0 {
			primeCount := int((targetPrimeBytes + pieceLen - 1) / pieceLen)
			maxIdx := min(end, numPieces)
			for p := begin + 1; p < begin+primeCount && p < maxIdx; p++ {
				t.Piece(p).SetPriority(bt.PiecePriorityReadahead)
			}
		}
	}
	if end-1 > begin && end-1 < numPieces {
		// Last piece helps demuxers locate MP4 moov atoms / MKV cues quickly.
		t.Piece(end - 1).SetPriority(bt.PiecePriorityHigh)
	}
}

func computeReadahead(maxCacheBytes, fileSize int64) int64 {
	ra := defaultReadaheadBytes
	if fileSize > 0 && fileSize < ra {
		ra = fileSize
	}
	if maxCacheBytes > 0 {
		halfCap := maxCacheBytes / 2
		if halfCap <= 0 {
			halfCap = maxCacheBytes
		}
		quarter := maxCacheBytes / 4
		if quarter > 0 && quarter >= minReadaheadBytes && quarter < ra {
			ra = quarter
		} else if quarter > 0 && quarter < minReadaheadBytes && halfCap < ra {
			ra = halfCap
		} else if halfCap < ra {
			ra = halfCap
		}
	}
	return ra
}

type lazyTorrentReadSeeker struct {
	ctx       context.Context
	file      *bt.File
	readahead int64

	offset    int64
	reader    bt.Reader
	readerPos int64
}

func (l *lazyTorrentReadSeeker) Seek(offset int64, whence int) (int64, error) {
	size := l.file.Length()
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = l.offset + offset
	case io.SeekEnd:
		target = size + offset
	default:
		return 0, errors.New("invalid seek whence")
	}
	if target < 0 {
		return 0, errors.New("negative seek offset")
	}
	l.offset = target
	return target, nil
}

func (l *lazyTorrentReadSeeker) Read(p []byte) (int, error) {
	if err := l.ctx.Err(); err != nil {
		return 0, err
	}
	size := l.file.Length()
	if l.offset >= size {
		return 0, io.EOF
	}
	if l.reader == nil {
		r := l.file.NewReader()
		r.SetContext(l.ctx)
		r.SetResponsive()
		r.SetReadahead(l.readahead)
		l.reader = r
		l.readerPos = 0
	}
	if l.readerPos != l.offset {
		pos, err := l.reader.Seek(l.offset, io.SeekStart)
		if err != nil {
			return 0, err
		}
		l.readerPos = pos
	}
	n, err := l.reader.ReadContext(l.ctx, p)
	l.offset += int64(n)
	l.readerPos += int64(n)
	return n, err
}

func (l *lazyTorrentReadSeeker) Close() error {
	if l.reader != nil {
		err := l.reader.Close()
		l.reader = nil
		return err
	}
	return nil
}

type discardLogHandler struct{}

func (discardLogHandler) Handle(analog.Record) {}

func silentLogger() analog.Logger {
	l := analog.NewLogger("mov-tui-torrent").FilterLevel(analog.Never)
	l.SetHandlers(discardLogHandler{})
	return l
}

func removeDirWithRetry(dir string) error {
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		err = os.RemoveAll(dir)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 40 * time.Millisecond)
	}
	return err
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
