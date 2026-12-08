package torrent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	bt "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/Zetyurko/mov-tui/internal/domain"
)

func TestInfoHashAndMagnetHelpers(t *testing.T) {
	validHex := "0123456789abcdef0123456789abcdef01234567"
	validB32 := "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	if !IsValidInfoHash(validHex) {
		t.Fatalf("expected 40-char hex hash to be valid")
	}
	if !IsValidInfoHash(validB32) {
		t.Fatalf("expected 32-char base32 hash to be valid")
	}
	if IsValidInfoHash("deadbeef") || IsValidInfoHash("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz") {
		t.Fatalf("expected malformed infoHash to be rejected")
	}

	if !IsTorrentSource(domain.StreamSource{InfoHash: validHex}) {
		t.Fatalf("expected valid InfoHash stream to be recognized as torrent")
	}
	if !IsTorrentSource(domain.StreamSource{URL: "magnet:?xt=urn:btih:" + validHex}) {
		t.Fatalf("expected magnet URI to be recognized as torrent")
	}
	if IsTorrentSource(domain.StreamSource{URL: "https://cdn.example.com/v.mp4", Format: "mp4"}) {
		t.Fatalf("did not expect plain HTTPS mp4 to be treated as torrent")
	}

	mag := BuildMagnetURI(validHex, "Movie.2025.mkv", []string{"udp://t1:1337/announce", "udp://t1:1337/announce", "https://t2/announce"})
	if !strings.Contains(mag, "xt=urn:btih:"+validHex) || strings.Count(mag, "t1%3A1337") != 1 || !strings.Contains(mag, "t2") {
		t.Fatalf("unexpected magnet URI: %q", mag)
	}
}

func TestSelectBestFileIndex(t *testing.T) {
	cands := []fileCandidate{
		{index: 0, path: "Movie/README.txt", size: 2048},
		{index: 1, path: "Movie/sample-trailer.mp4", size: 20 * 1024 * 1024},
		{index: 2, path: "Movie/Feature.Film.2025.1080p.mkv", size: 2 * 1024 * 1024 * 1024},
		{index: 3, path: "Movie/Extras.avi", size: 100 * 1024 * 1024},
	}

	idx, err := selectBestFileIndex(cands, nil, "", 0, 0)
	if err != nil || idx != 2 {
		t.Fatalf("expected largest non-sample video idx=2, got idx=%d err=%v", idx, err)
	}

	zero := 0
	idx0, err := selectBestFileIndex(cands, &zero, "", 0, 0)
	if err != nil || idx0 != 0 {
		t.Fatalf("expected explicit fileIdx=0 to win, got idx=%d err=%v", idx0, err)
	}

	idxPref, err := selectBestFileIndex(cands, nil, "Extras.avi", 0, 0)
	if err != nil || idxPref != 3 {
		t.Fatalf("expected preferred filename idx=3, got idx=%d err=%v", idxPref, err)
	}
}

func TestSelectBestFileIndexBatchEpisodeMatching(t *testing.T) {
	// 1. SeaDex batch with NCOP, OVA, and S01E01..S01E28
	seadexBatch := []fileCandidate{
		{index: 0, path: "Frieren/Extras/NCOP1.mkv", size: 120 * 1024 * 1024},
		{index: 1, path: "Frieren/OVA 01.mkv", size: 900 * 1024 * 1024},
		{index: 2, path: "Frieren/Frieren Beyond Journey's End - S01E01 (BD 1080p) [Dual Audio].mkv", size: 800 * 1024 * 1024},
		{index: 3, path: "Frieren/Frieren Beyond Journey's End - S01E05 (BD 1080p) [Dual Audio].mkv", size: 750 * 1024 * 1024},
		{index: 4, path: "Frieren/Frieren Beyond Journey's End - S01E28 (BD 1080p) [Dual Audio].mkv", size: 950 * 1024 * 1024},
	}
	idx, err := selectBestFileIndex(seadexBatch, nil, "", 1, 5)
	if err != nil || idx != 3 {
		t.Fatalf("expected SeaDex S01E05 idx=3, got idx=%d err=%v", idx, err)
	}

	// 2. Fansub batch: 10bit / x265 / 1080p / 2023 must NOT false-match ep 10 or 5
	fansubBatch := []fileCandidate{
		{index: 0, path: "[SubsPlease] Sousou no Frieren - 01 (1080p) [10bit x265] (2023) [ABCDEF12].mkv", size: 500 * 1024 * 1024},
		{index: 1, path: "[SubsPlease] Sousou no Frieren - 05 (1080p) [10bit x265] (2023) [12345678].mkv", size: 480 * 1024 * 1024},
		{index: 2, path: "[SubsPlease] Sousou no Frieren - 10 (1080p) [10bit x265] (2023) [CAFEBABE].mkv", size: 520 * 1024 * 1024},
		{index: 3, path: "[SubsPlease] Sousou no Frieren - 26 (1080p) [10bit x265] (2023) [DEADBEEF].mkv", size: 510 * 1024 * 1024},
	}
	idx, err = selectBestFileIndex(fansubBatch, nil, "", 1, 5)
	if err != nil || idx != 1 {
		t.Fatalf("expected fansub ep 05 idx=1, got idx=%d err=%v", idx, err)
	}
	idx, err = selectBestFileIndex(fansubBatch, nil, "", 1, 10)
	if err != nil || idx != 2 {
		t.Fatalf("expected fansub ep 10 idx=2, got idx=%d err=%v", idx, err)
	}

	// 3. Multi-season batch: S01E05 vs S02E05
	multiSeason := []fileCandidate{
		{index: 0, path: "Show/Season 1/Show - S01E05.mkv", size: 700 * 1024 * 1024},
		{index: 1, path: "Show/Season 2/Show - S02E05.mkv", size: 650 * 1024 * 1024},
	}
	idx, err = selectBestFileIndex(multiSeason, nil, "", 2, 5)
	if err != nil || idx != 1 {
		t.Fatalf("expected S02E05 idx=1, got idx=%d err=%v", idx, err)
	}

	// 4. preferredName matching basename inside subfolder
	idx, err = selectBestFileIndex(seadexBatch, nil, "Frieren Beyond Journey's End - S01E28 (BD 1080p) [Dual Audio].mkv", 1, 5)
	if err != nil || idx != 4 {
		t.Fatalf("expected preferredName idx=4, got idx=%d err=%v", idx, err)
	}
}

func TestEngineSweepStaleCleansOrphanedSessionDirs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "torrent-cache")
	stale := filepath.Join(root, sessionDirPrefix+"stale123")
	keep := filepath.Join(root, "keep-other")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatalf("mkdir stale failed: %v", err)
	}
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatalf("mkdir keep failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stale, "piece.dat"), []byte("junk"), 0o644); err != nil {
		t.Fatalf("write stale piece failed: %v", err)
	}

	eng := NewEngine(Config{CacheDir: root})
	if err := eng.SweepStale(); err != nil {
		t.Fatalf("SweepStale failed: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected stale session dir to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("expected unrelated dir to be preserved, err=%v", err)
	}
}

func TestEngineLoopbackHTTPStreamingThresholdAndCleanup(t *testing.T) {
	seedDir := t.TempDir()
	mediaDir := filepath.Join(seedDir, "Bundle")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir mediaDir failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "readme.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatalf("write readme failed: %v", err)
	}

	// Build a deterministic 256 KiB binary video payload split across multiple 32 KiB pieces.
	payload := make([]byte, 256*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	videoPath := filepath.Join(mediaDir, "Feature.mkv")
	if err := os.WriteFile(videoPath, payload, 0o644); err != nil {
		t.Fatalf("write video payload failed: %v", err)
	}

	info := metainfo.Info{
		PieceLength: 32 * 1024,
	}
	if err := info.BuildFromFilePath(mediaDir); err != nil {
		t.Fatalf("BuildFromFilePath failed: %v", err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("marshal info failed: %v", err)
	}

	seedCfg := bt.NewDefaultClientConfig()
	seedCfg.ListenHost = bt.LoopbackListenHost
	seedCfg.ListenPort = 0
	seedCfg.NoDHT = true
	seedCfg.DisableTrackers = true
	seedCfg.NoDefaultPortForwarding = true
	seedCfg.DataDir = seedDir
	seedCfg.DefaultStorage = storage.NewFileWithCompletion(seedDir, storage.NewMapPieceCompletion())
	seedCfg.Seed = true
	seedCfg.DisableWebtorrent = true
	seedCfg.Logger = silentLogger()

	seeder, err := bt.NewClient(seedCfg)
	if err != nil {
		t.Fatalf("start seeder client failed: %v", err)
	}
	defer seeder.Close()

	meta := metainfo.MetaInfo{InfoBytes: infoBytes}
	ih := meta.HashInfoBytes()

	seederTor, err := seeder.AddTorrent(&meta)
	if err != nil {
		t.Fatalf("seeder AddTorrent failed: %v", err)
	}
	<-seederTor.GotInfo()
	if err := seederTor.VerifyDataContext(context.Background()); err != nil {
		t.Fatalf("seeder VerifyData failed: %v", err)
	}

	cacheRoot := filepath.Join(t.TempDir(), "torrent-cache")
	eng := NewEngine(Config{
		CacheDir:        cacheRoot,
		MaxCacheBytes:   96 * 1024, // Smaller than total 256 KiB payload to exercise capped storage eviction.
		MetadataTimeout: 15 * time.Second,
		DisableDHT:      true,
		Trackers:        []string{},
		StaticPeers:     []string{fmt.Sprintf("127.0.0.1:%d", seeder.LocalPort())},
	})
	defer eng.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sess, err := eng.Start(ctx, domain.StreamSource{
		Format:   "torrent",
		InfoHash: ih.HexString(),
	})
	if err != nil {
		t.Fatalf("Engine.Start failed: %v", err)
	}

	if !strings.HasPrefix(sess.URL(), "http://127.0.0.1:") {
		t.Fatalf("expected localhost HTTP stream URL, got %q", sess.URL())
	}
	if !strings.HasSuffix(sess.FileName(), "Feature.mkv") {
		t.Fatalf("expected largest video file Feature.mkv, got %q", sess.FileName())
	}
	if sess.FileSize() != int64(len(payload)) {
		t.Fatalf("expected file size %d, got %d", len(payload), sess.FileSize())
	}

	// 1. Test HTTP Range request near the tail (like mpv reading MKV cues / MP4 moov atom).
	rangeCtx, rangeCancel := context.WithTimeout(ctx, 10*time.Second)
	defer rangeCancel()
	reqRange, _ := http.NewRequestWithContext(rangeCtx, http.MethodGet, sess.URL(), nil)
	reqRange.Header.Set("Range", "bytes=196608-229375")
	respRange, err := http.DefaultClient.Do(reqRange)
	if err != nil {
		t.Fatalf("Range request failed: %v", err)
	}
	rangeBody, err := io.ReadAll(respRange.Body)
	respRange.Body.Close()
	if err != nil {
		t.Fatalf("read Range body failed: %v", err)
	}
	if respRange.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected HTTP 206 Partial Content, got %d", respRange.StatusCode)
	}
	if !bytes.Equal(rangeBody, payload[196608:229376]) {
		t.Fatalf("tail range payload mismatch (got %d bytes)", len(rangeBody))
	}

	// 2. Test full sequential HTTP stream read across capped cache threshold.
	reqFull, _ := http.NewRequestWithContext(ctx, http.MethodGet, sess.URL(), nil)
	respFull, err := http.DefaultClient.Do(reqFull)
	if err != nil {
		t.Fatalf("full GET failed: %v", err)
	}
	fullBody, err := io.ReadAll(respFull.Body)
	respFull.Body.Close()
	if err != nil {
		t.Fatalf("read full stream failed: %v", err)
	}
	if sha256.Sum256(fullBody) != sha256.Sum256(payload) {
		t.Fatalf("streamed file SHA-256 mismatch (got %d bytes, want %d bytes)", len(fullBody), len(payload))
	}

	// Verify filecache bounded filled bytes near threshold (single write <= chunk/piece may briefly add 32KiB before trim).
	stats, ok := eng.ActiveStats()
	if !ok {
		t.Fatalf("expected ActiveStats to be reported")
	}
	if stats.CacheUsedBytes > 128*1024 {
		t.Fatalf("expected filecache eviction to keep disk usage bounded near 96 KiB, got %d bytes", stats.CacheUsedBytes)
	}

	// 3. Verify closing session removes temporary disk cache directory cleanly.
	sessionCacheDir := sess.cacheDir
	if err := sess.Close(); err != nil {
		t.Fatalf("Session.Close failed: %v", err)
	}
	if _, err := os.Stat(sessionCacheDir); !os.IsNotExist(err) {
		t.Fatalf("expected session cache dir %q to be deleted after Close, stat err=%v", sessionCacheDir, err)
	}
}

func TestStartWithProgressAndCancellation(t *testing.T) {
	eng := NewEngine(Config{
		CacheDir:        t.TempDir(),
		MetadataTimeout: 5 * time.Second,
		DisableDHT:      true,
	})
	defer eng.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 650*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var stages []string
	_, err := eng.StartWithProgress(ctx, domain.StreamSource{
		Format:   "torrent",
		InfoHash: "0123456789abcdef0123456789abcdef01234567",
	}, func(p Progress) {
		mu.Lock()
		stages = append(stages, p.Stage)
		mu.Unlock()
	})
	if err == nil {
		t.Fatalf("expected cancellation error for unreachable infoHash")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stages) == 0 || stages[0] != "connecting" {
		t.Fatalf("expected initial 'connecting' stage, got %v", stages)
	}
}

func TestExtractInfoHashAndConcurrentTrackerTiers(t *testing.T) {
	if len(defaultPublicTrackers) < 10 {
		t.Fatalf("expected >= 10 default public trackers, got %d", len(defaultPublicTrackers))
	}
	hexHash := "0123456789ABCDEF0123456789ABCDEF01234567"
	if got := ExtractInfoHash(domain.StreamSource{InfoHash: hexHash}); got != strings.ToLower(hexHash) {
		t.Fatalf("expected lowercased InfoHash, got %q", got)
	}
	mag := "magnet:?xt=urn:btih:" + hexHash + "&dn=Test"
	if got := ExtractInfoHash(domain.StreamSource{URL: mag}); got != strings.ToLower(hexHash) {
		t.Fatalf("expected infoHash extracted from magnet URI, got %q", got)
	}
	if got := ExtractInfoHash(domain.StreamSource{URL: "https://cdn.example/video.mp4"}); got != "" {
		t.Fatalf("expected empty infoHash for direct HTTP URL, got %q", got)
	}

	if got := normalizeTrackerURL("udp://tracker.opentrackr.org:1337/announce"); got != "udp://tracker.opentrackr.org:1337" {
		t.Fatalf("expected stripped /announce on public UDP tracker, got %q", got)
	}
	if got := normalizeTrackerURL("udp://priv.example:1337/secretkey/announce"); got != "udp://priv.example:1337/secretkey/announce" {
		t.Fatalf("expected private UDP tracker path preserved, got %q", got)
	}
	if got := normalizeTrackerURL("https://tracker.example/announce"); got != "https://tracker.example/announce" {
		t.Fatalf("expected HTTPS tracker path preserved, got %q", got)
	}

	tiers := mergeTrackers(
		[][]string{{"udp://t1:1337/announce", "udp://t2:1337/announce"}},
		[]string{"udp://t1:1337", "udp://t2:1337/announce", "udp://t3:6969/announce", ""},
	)
	if len(tiers) != 3 {
		t.Fatalf("expected 3 concurrent single-tracker tiers after normalization dedupe, got %d (%v)", len(tiers), tiers)
	}
	if tiers[0][0] != "udp://t1:1337" {
		t.Fatalf("expected normalized tracker udp://t1:1337, got %q", tiers[0][0])
	}
	for i, tier := range tiers {
		if len(tier) != 1 {
			t.Fatalf("expected tier %d to have 1 tracker for concurrent announce, got %v", i, tier)
		}
	}
}
