package subtitles

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	syncSampleRate  = 8000
	syncBinSec      = 0.05 // 50ms per bin (20 bins/sec)
	syncWindowSec   = 180.0
	syncMaxShiftSec = 20.0
)

// Cue represents a parsed subtitle dialogue interval in milliseconds.
type Cue struct {
	StartMs int64
	EndMs   int64
}

var (
	reSRTTimestamp = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})[,.](\d{3})`)
	reVTTShortTS   = regexp.MustCompile(`(\d{2}):(\d{2})\.(\d{3})`)
	reCueArrowLine = regexp.MustCompile(`^((?:\d{1,2}:)?\d{2}:\d{2}[,.]\d{3})\s*-->\s*((?:\d{1,2}:)?\d{2}:\d{2}[,.]\d{3})(.*)$`)
)

func parseTimestampMs(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if m := reSRTTimestamp.FindStringSubmatch(raw); len(m) == 5 {
		h, _ := strconv.ParseInt(m[1], 10, 64)
		mi, _ := strconv.ParseInt(m[2], 10, 64)
		s, _ := strconv.ParseInt(m[3], 10, 64)
		ms, _ := strconv.ParseInt(m[4], 10, 64)
		return ((h*3600 + mi*60 + s) * 1000) + ms, true
	}
	if m := reVTTShortTS.FindStringSubmatch(raw); len(m) == 4 {
		mi, _ := strconv.ParseInt(m[1], 10, 64)
		s, _ := strconv.ParseInt(m[2], 10, 64)
		ms, _ := strconv.ParseInt(m[3], 10, 64)
		return ((mi*60 + s) * 1000) + ms, true
	}
	return 0, false
}

func formatTimestampMs(ms int64, sep byte) string {
	if ms < 0 {
		ms = 0
	}
	h := ms / 3600000
	ms %= 3600000
	mi := ms / 60000
	ms %= 60000
	s := ms / 1000
	rem := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", h, mi, s, sep, rem)
}

// ParseSubtitleCues extracts dialogue cue intervals from SRT or VTT subtitle text.
func ParseSubtitleCues(content string) []Cue {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	cues := make([]Cue, 0, 128)
	for _, line := range lines {
		m := reCueArrowLine.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) < 3 {
			continue
		}
		startMs, ok1 := parseTimestampMs(m[1])
		endMs, ok2 := parseTimestampMs(m[2])
		if !ok1 || !ok2 || endMs <= startMs {
			continue
		}
		cues = append(cues, Cue{StartMs: startMs, EndMs: endMs})
	}
	return cues
}

// ShiftSubtitleContent shifts all SRT/VTT cue timestamps by offsetMs (clamped >= 0).
func ShiftSubtitleContent(content string, offsetMs int64) (string, int) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	shiftedCount := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		m := reCueArrowLine.FindStringSubmatch(trimmed)
		if len(m) < 4 {
			continue
		}
		startMs, ok1 := parseTimestampMs(m[1])
		endMs, ok2 := parseTimestampMs(m[2])
		if !ok1 || !ok2 {
			continue
		}
		var sep byte = ','
		if strings.Contains(m[1], ".") {
			sep = '.'
		}
		newStart := startMs + offsetMs
		newEnd := endMs + offsetMs
		if newStart < 0 {
			newStart = 0
		}
		if newEnd < 0 {
			newEnd = 0
		}
		lines[i] = fmt.Sprintf("%s --> %s%s", formatTimestampMs(newStart, sep), formatTimestampMs(newEnd, sep), m[3])
		shiftedCount++
	}
	return strings.Join(lines, "\n"), shiftedCount
}

// ComputeRMSBins converts mono 16-bit little-endian PCM bytes into per-bin RMS values.
func ComputeRMSBins(pcm []byte, samplesPerBin int) []float64 {
	if samplesPerBin <= 0 || len(pcm) < 2 {
		return nil
	}
	totalSamples := len(pcm) / 2
	numBins := totalSamples / samplesPerBin
	if numBins == 0 {
		return nil
	}
	bins := make([]float64, numBins)
	for b := 0; b < numBins; b++ {
		var sumSq float64
		base := b * samplesPerBin * 2
		for s := 0; s < samplesPerBin; s++ {
			off := base + s*2
			sample := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
			v := float64(sample) / 32768.0
			sumSq += v * v
		}
		bins[b] = math.Sqrt(sumSq / float64(samplesPerBin))
	}
	return bins
}

// EstimateAudioSubtitleOffset cross-correlates an audio speech-band RMS envelope
// against subtitle cues over [-20s, +20s] and returns the recommended shift (in seconds)
// to add to subtitle timestamps, along with a z-score confidence metric.
func EstimateAudioSubtitleOffset(audioRMS []float64, binSec float64, windowStartSec float64, cues []Cue) (float64, float64) {
	if len(audioRMS) < 40 || len(cues) < 4 || binSec <= 0 {
		return 0, 0
	}

	sorted := append([]float64(nil), audioRMS...)
	sort.Float64s(sorted)
	p30 := sorted[int(float64(len(sorted))*0.30)]
	p85 := sorted[int(float64(len(sorted))*0.85)]
	thresh := p30 + 0.35*(p85-p30)
	if thresh < 0.008 {
		thresh = 0.008
	}

	n := len(audioRMS)
	audioSpeech := make([]float64, n)
	audioActive := 0
	for i, v := range audioRMS {
		if v >= thresh {
			audioSpeech[i] = 1.0
			if i > 0 {
				audioSpeech[i-1] = 1.0
			}
			if i+1 < n {
				audioSpeech[i+1] = 1.0
			}
		}
	}
	for _, v := range audioSpeech {
		if v > 0 {
			audioActive++
		}
	}
	if audioActive < 10 || audioActive > n-5 {
		return 0, 0
	}

	maxShiftBins := int(math.Round(syncMaxShiftSec / binSec))
	subStartSec := windowStartSec - syncMaxShiftSec
	subLen := n + 2*maxShiftBins
	subSpeech := make([]float64, subLen)
	subHitsInWindow := 0

	for _, c := range cues {
		cStart := float64(c.StartMs) / 1000.0
		cEnd := float64(c.EndMs) / 1000.0
		b0 := int(math.Floor((cStart - subStartSec) / binSec))
		b1 := int(math.Ceil((cEnd - subStartSec) / binSec))
		if b1 < 0 || b0 >= subLen {
			continue
		}
		if b0 < 0 {
			b0 = 0
		}
		if b1 >= subLen {
			b1 = subLen - 1
		}
		for b := b0; b <= b1; b++ {
			subSpeech[b] = 1.0
			if b >= maxShiftBins && b < maxShiftBins+n {
				subHitsInWindow++
			}
		}
	}
	if subHitsInWindow < 10 {
		return 0, 0
	}

	stepBins := 2 // 0.1s step at 50ms bins
	type cand struct {
		shiftBins int
		score     float64
	}
	cands := make([]cand, 0, (2*maxShiftBins)/stepBins+1)
	bestScore := math.Inf(-1)
	bestShift := 0
	zeroScore := 0.0
	var sumScore float64

	for shift := -maxShiftBins; shift <= maxShiftBins; shift += stepBins {
		// Positive shift means subtitles need to move later (+shift):
		// audio at time t corresponds to subtitle at (t - shift).
		var hits, falsePos, subCount float64
		for i := 0; i < n; i++ {
			si := i + maxShiftBins - shift
			if si < 0 || si >= subLen {
				continue
			}
			sv := subSpeech[si]
			if sv <= 0 {
				continue
			}
			subCount += sv
			if audioSpeech[i] > 0 {
				hits += 1.0
			} else {
				falsePos += 1.0
			}
		}
		score := 0.0
		if subCount >= 10 {
			score = (hits - 0.35*falsePos) / subCount
		}
		cands = append(cands, cand{shiftBins: shift, score: score})
		sumScore += score
		if shift == 0 {
			zeroScore = score
		}
		if score > bestScore {
			bestScore = score
			bestShift = shift
		}
	}

	if len(cands) == 0 {
		return 0, 0
	}
	mean := sumScore / float64(len(cands))
	var variance float64
	for _, c := range cands {
		d := c.score - mean
		variance += d * d
	}
	stdDev := math.Sqrt(variance / float64(len(cands)))
	if stdDev < 1e-6 {
		return 0, 0
	}
	confidence := (bestScore - mean) / stdDev
	if bestScore <= zeroScore+0.04 {
		return 0, 0
	}
	offset := float64(bestShift) * binSec
	if math.Abs(offset) >= syncMaxShiftSec-0.5 {
		return 0, 0
	}
	return offset, confidence
}

const (
	cueSyncMaxShiftSec = 30.0
	cueSyncWindowEndMs = 1200 * 1000 // first 20 minutes
)

// EstimateCueToCueOffset aligns targetCues to refCues over [-30s, +30s] in 50ms steps.
// Returns (offsetSecToAddToTarget, zScore, overlapRatio).
func EstimateCueToCueOffset(refCues, targetCues []Cue) (float64, float64, float64) {
	filterCues := func(in []Cue) []Cue {
		out := make([]Cue, 0, len(in))
		for _, c := range in {
			if c.StartMs >= 20000 && c.StartMs <= cueSyncWindowEndMs && c.EndMs > c.StartMs {
				out = append(out, c)
			}
		}
		return out
	}
	rCues := filterCues(refCues)
	tCues := filterCues(targetCues)
	if len(rCues) < 8 || len(tCues) < 8 {
		return 0, 0, 0
	}

	var maxEndMs int64
	for _, c := range rCues {
		if c.EndMs > maxEndMs {
			maxEndMs = c.EndMs
		}
	}
	for _, c := range tCues {
		if c.EndMs > maxEndMs {
			maxEndMs = c.EndMs
		}
	}
	if maxEndMs > cueSyncWindowEndMs {
		maxEndMs = cueSyncWindowEndMs
	}

	numBins := int(maxEndMs/50) + 2
	if numBins < 100 {
		return 0, 0, 0
	}
	refBins := make([]bool, numBins)
	for _, c := range rCues {
		if c.StartMs > cueSyncWindowEndMs {
			continue
		}
		b0 := max(0, int(c.StartMs/50))
		b1 := min(numBins-1, int(c.EndMs/50))
		for b := b0; b <= b1; b++ {
			refBins[b] = true
		}
	}
	targetBins := make([]bool, numBins)
	targetActive := 0
	for _, c := range tCues {
		if c.StartMs > cueSyncWindowEndMs {
			continue
		}
		b0 := max(0, int(c.StartMs/50))
		b1 := min(numBins-1, int(c.EndMs/50))
		for b := b0; b <= b1; b++ {
			if !targetBins[b] {
				targetBins[b] = true
				targetActive++
			}
		}
	}
	if targetActive < 20 {
		return 0, 0, 0
	}

	maxShift := int(cueSyncMaxShiftSec / syncBinSec) // 600 bins = 30s
	hits := make([]float64, 2*maxShift+1)
	bestHits := -1.0
	bestShift := 0
	zeroHits := 0.0
	var sumHits float64

	for idx, sh := 0, -maxShift; sh <= maxShift; idx, sh = idx+1, sh+1 {
		startI := max(0, sh)
		endI := min(numBins, numBins+sh)
		var h float64
		for i := startI; i < endI; i++ {
			if refBins[i] && targetBins[i-sh] {
				h += 1.0
			}
		}
		hits[idx] = h
		sumHits += h
		if sh == 0 {
			zeroHits = h
		}
		if h > bestHits {
			bestHits = h
			bestShift = sh
		}
	}

	mean := sumHits / float64(len(hits))
	var variance float64
	for _, h := range hits {
		d := h - mean
		variance += d * d
	}
	stdDev := math.Sqrt(variance / float64(len(hits)))
	if stdDev < 1e-6 {
		return 0, 0, 0
	}
	zScore := (bestHits - mean) / stdDev
	overlapRatio := bestHits / float64(targetActive)
	if zScore < 3.0 || overlapRatio < 0.65 || bestHits <= zeroHits*1.05 || bestShift <= -590 || bestShift >= 590 {
		return 0, zScore, overlapRatio
	}
	return float64(bestShift) * syncBinSec, zScore, overlapRatio
}

// SyncSubtitleToReferenceFile aligns targetPath timestamps against a high-confidence reference subtitle file.
// Returns (resultPath, appliedOffsetSec, error). On low confidence or small offset (<0.30s), returns (targetPath, 0, nil).
func SyncSubtitleToReferenceFile(refPath, targetPath string) (string, float64, error) {
	if strings.TrimSpace(refPath) == "" || strings.TrimSpace(targetPath) == "" || refPath == targetPath {
		return targetPath, 0, nil
	}
	refRaw, err := os.ReadFile(refPath)
	if err != nil {
		return targetPath, 0, err
	}
	tgtRaw, err := os.ReadFile(targetPath)
	if err != nil {
		return targetPath, 0, err
	}
	refCues := ParseSubtitleCues(string(refRaw))
	tgtContent := string(tgtRaw)
	tgtCues := ParseSubtitleCues(tgtContent)

	offsetSec, zScore, overlap := EstimateCueToCueOffset(refCues, tgtCues)
	if math.Abs(offsetSec) < 0.30 || zScore < 3.0 || overlap < 0.65 {
		return targetPath, 0, nil
	}

	offsetMs := int64(math.Round(offsetSec * 1000.0))
	shifted, count := ShiftSubtitleContent(tgtContent, offsetMs)
	if count == 0 {
		return targetPath, 0, nil
	}

	ext := filepath.Ext(targetPath)
	base := strings.TrimSuffix(targetPath, ext)
	if strings.HasSuffix(base, ".refsync") {
		base = strings.TrimSuffix(base, ".refsync")
	}
	syncedPath := base + ".refsync" + ext
	if err := os.WriteFile(syncedPath, []byte(shifted), 0o600); err != nil {
		return targetPath, 0, err
	}
	return syncedPath, offsetSec, nil
}

// AutoSyncSubtitleFile uses ffmpeg to extract a 3-minute speech-band audio envelope
// from videoURL and shifts subPath timestamps if a confident offset (>= 0.35s) is detected.
// Returns (resultPath, appliedOffsetSec, error). On low confidence, returns (subPath, 0, nil).
func AutoSyncSubtitleFile(ctx context.Context, ffmpegPath, videoURL string, headers map[string]string, subPath string, resumeAtSec float64) (string, float64, error) {
	if strings.TrimSpace(videoURL) == "" || strings.TrimSpace(subPath) == "" {
		return subPath, 0, nil
	}
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	resolvedBin, err := exec.LookPath(bin)
	if err != nil {
		return subPath, 0, nil
	}

	rawSub, err := os.ReadFile(subPath)
	if err != nil {
		return subPath, 0, err
	}
	content := string(rawSub)
	cues := ParseSubtitleCues(content)
	if len(cues) < 5 {
		return subPath, 0, nil
	}

	windowStart := 60.0
	if resumeAtSec > 30 {
		windowStart = resumeAtSec
	} else {
		for _, c := range cues {
			if c.StartMs >= 20000 {
				ws := float64(c.StartMs)/1000.0 - 10.0
				if ws < 15.0 {
					ws = 15.0
				}
				windowStart = ws
				break
			}
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-ss", fmt.Sprintf("%.2f", windowStart),
		"-t", fmt.Sprintf("%.0f", syncWindowSec),
	}
	if len(headers) > 0 {
		var hdrBuf strings.Builder
		for k, v := range headers {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				continue
			}
			hdrBuf.WriteString(k)
			hdrBuf.WriteString(": ")
			hdrBuf.WriteString(v)
			hdrBuf.WriteString("\r\n")
		}
		if hdrBuf.Len() > 0 {
			args = append(args, "-headers", hdrBuf.String())
		}
	}
	args = append(args,
		"-i", videoURL,
		"-vn", "-sn", "-dn",
		"-ac", "1",
		"-ar", strconv.Itoa(syncSampleRate),
		"-af", "highpass=f=250,lowpass=f=3400",
		"-f", "s16le",
		"pipe:1",
	)

	cmd := exec.CommandContext(runCtx, resolvedBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && stdout.Len() < syncSampleRate*2*20 {
		return subPath, 0, fmt.Errorf("ffmpeg audio extract: %w", err)
	}

	samplesPerBin := int(math.Round(float64(syncSampleRate) * syncBinSec))
	rms := ComputeRMSBins(stdout.Bytes(), samplesPerBin)
	// Require at least 60s of extracted audio (1200 bins at 50ms) before trusting correlation.
	if len(rms) < 1200 {
		return subPath, 0, nil
	}
	offsetSec, confidence := EstimateAudioSubtitleOffset(rms, syncBinSec, windowStart, cues)
	if math.Abs(offsetSec) < 0.35 || math.Abs(offsetSec) >= syncMaxShiftSec-0.5 || confidence < 2.5 {
		return subPath, 0, nil
	}

	offsetMs := int64(math.Round(offsetSec * 1000.0))
	shifted, count := ShiftSubtitleContent(content, offsetMs)
	if count == 0 {
		return subPath, 0, nil
	}

	ext := filepath.Ext(subPath)
	base := strings.TrimSuffix(subPath, ext)
	if strings.HasSuffix(base, ".synced") {
		base = strings.TrimSuffix(base, ".synced")
	}
	syncedPath := base + ".synced" + ext
	if err := os.WriteFile(syncedPath, []byte(shifted), 0o600); err != nil {
		return subPath, 0, err
	}
	return syncedPath, offsetSec, nil
}
