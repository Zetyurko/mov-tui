package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/dop251/goja"
	"github.com/Zetyurko/mov-tui/internal/domain"
)

// ExtractorRegistry resolves embed and playlist stream candidates using Go and JS extractors.
type ExtractorRegistry struct {
	client      *http.Client
	httpTimeout time.Duration
	execTimeout time.Duration
	jsExtractors []*JSExtractor
}

// NewExtractorRegistry builds a registry initialized with built-in Go extractors.
func NewExtractorRegistry(httpTimeout, execTimeout time.Duration, allowPrivate bool) *ExtractorRegistry {
	return &ExtractorRegistry{
		client:      NewGuardedHTTPClient(httpTimeout, allowPrivate),
		httpTimeout: httpTimeout,
		execTimeout: execTimeout,
	}
}

// AddJSExtractor compiles and registers a repo-provided JS extractor.
func (r *ExtractorRegistry) AddJSExtractor(source string, allowPrivate bool) (*JSExtractor, error) {
	ext, err := CompileJSExtractor(source, r.httpTimeout, r.execTimeout, allowPrivate)
	if err != nil {
		return nil, err
	}
	r.jsExtractors = append(r.jsExtractors, ext)
	return ext, nil
}

// ResolveStreams expands "embed" and master "hls" candidates, dropping any failed embeds
// before returning sorted playable streams.
func (r *ExtractorRegistry) ResolveStreams(ctx context.Context, raw []domain.StreamSource) ([]domain.StreamSource, []string) {
	var resolved []domain.StreamSource
	var warnings []string

	for _, src := range raw {
		switch strings.ToLower(src.Format) {
		case "embed":
			expanded, err := r.resolveEmbed(ctx, src)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("dropped embed %s (%s): %v", src.Server, src.URL, err))
				continue
			}
			for _, ex := range expanded {
				if strings.EqualFold(ex.Format, "hls") {
					resolved = append(resolved, r.maybeExpandHLS(ctx, ex)...)
				} else {
					resolved = append(resolved, ex)
				}
			}
		case "hls":
			resolved = append(resolved, r.maybeExpandHLS(ctx, src)...)
		default:
			resolved = append(resolved, normalizeQuality(src))
		}
	}

	sort.SliceStable(resolved, func(i, j int) bool {
		return resolved[i].Quality > resolved[j].Quality
	})
	return resolved, warnings
}

func (r *ExtractorRegistry) resolveEmbed(ctx context.Context, src domain.StreamSource) ([]domain.StreamSource, error) {
	for _, ext := range r.jsExtractors {
		if ext.Match(ctx, src.URL) {
			out, err := ext.Extract(ctx, src)
			if err != nil {
				return nil, err
			}
			if len(out) > 0 {
				return out, nil
			}
		}
	}

	// Built-in generic HTML5 <video>/<source> extractor fallback.
	reqCtx, cancel := context.WithTimeout(ctx, r.httpTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, src.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	for k, v := range src.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embed returned HTTP %d", resp.StatusCode)
	}

	doc, err := goquery.NewDocumentFromReader(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}

	var found []domain.StreamSource
	addCandidate := func(rawURL string) {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			return
		}
		abs := resolveURL(src.URL, rawURL)
		format := "mp4"
		if strings.Contains(strings.ToLower(abs), ".m3u8") {
			format = "hls"
		}
		found = append(found, domain.StreamSource{
			URL:          abs,
			Quality:      src.Quality,
			QualityLabel: src.QualityLabel,
			Server:       src.Server,
			Format:       format,
			Audio:        src.Audio,
			Hardsub:      src.Hardsub,
			Headers:      src.Headers,
			Subtitles:    src.Subtitles,
		})
	}
	doc.Find("video").Each(func(_ int, s *goquery.Selection) {
		if v, ok := s.Attr("src"); ok {
			addCandidate(v)
		}
	})
	doc.Find("video source, source").Each(func(_ int, s *goquery.Selection) {
		if v, ok := s.Attr("src"); ok {
			addCandidate(v)
		}
	})
	if len(found) == 0 {
		return nil, fmt.Errorf("no matching extractor or html5 video source found")
	}
	return found, nil
}

func (r *ExtractorRegistry) maybeExpandHLS(ctx context.Context, src domain.StreamSource) []domain.StreamSource {
	reqCtx, cancel := context.WithTimeout(ctx, r.httpTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, src.URL, nil)
	if err != nil {
		return []domain.StreamSource{normalizeQuality(src)}
	}
	req.Header.Set("User-Agent", "mov-tui/1.0")
	for k, v := range src.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return []domain.StreamSource{normalizeQuality(src)}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return []domain.StreamSource{normalizeQuality(src)}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return []domain.StreamSource{normalizeQuality(src)}
	}
	parsed := ParseM3U8(string(body), src.URL)
	if !parsed.IsMaster || len(parsed.Variants) == 0 {
		return []domain.StreamSource{normalizeQuality(src)}
	}

	var subs []domain.SubtitleTrack
	if !src.Hardsub {
		subs = append([]domain.SubtitleTrack{}, src.Subtitles...)
		subs = append(subs, parsed.Subtitles...)
	} else {
		src.Subtitles = nil
	}

	if parsed.HasSeparateAudio {
		bestQ := 0
		bestLabel := ""
		for _, v := range parsed.Variants {
			if v.Quality > bestQ {
				bestQ = v.Quality
				bestLabel = v.QualityLabel
			}
		}
		if bestQ > 0 && (src.Quality == 0 || bestQ > src.Quality) {
			src.Quality = bestQ
			src.QualityLabel = bestLabel
		}
		src.Subtitles = subs
		return []domain.StreamSource{normalizeQuality(src)}
	}

	out := make([]domain.StreamSource, 0, len(parsed.Variants))
	for _, v := range parsed.Variants {
		srv := src.Server
		if srv == "" {
			srv = "HLS"
		}
		out = append(out, domain.StreamSource{
			URL:          v.URL,
			Quality:      v.Quality,
			QualityLabel: v.QualityLabel,
			Server:       srv,
			Format:       "hls",
			Audio:        src.Audio,
			Hardsub:      src.Hardsub,
			Headers:      src.Headers,
			Subtitles:    subs,
		})
	}
	return out
}

func normalizeQuality(src domain.StreamSource) domain.StreamSource {
	if src.QualityLabel == "" {
		if src.Quality > 0 {
			src.QualityLabel = fmt.Sprintf("%dp", src.Quality)
		} else {
			src.QualityLabel = "Auto"
		}
	}
	return src
}

// JSExtractor executes a repo-supplied JS extractor inside its own compiled *goja.Program
// and fresh VM per call.
type JSExtractor struct {
	manifest    domain.ExtractorManifest
	program     *goja.Program
	client      *http.Client
	httpTimeout time.Duration
	execTimeout time.Duration
}

// CompileJSExtractor compiles a JS extractor script and validates its manifest and apiVersion.
func CompileJSExtractor(source string, httpTimeout, execTimeout time.Duration, allowPrivate bool) (*JSExtractor, error) {
	prog, err := goja.Compile("extractor.js", source, true)
	if err != nil {
		return nil, fmt.Errorf("compile extractor: %w", err)
	}

	ext := &JSExtractor{
		program:     prog,
		client:      NewGuardedHTTPClient(httpTimeout, allowPrivate),
		httpTimeout: httpTimeout,
		execTimeout: execTimeout,
	}

	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	_, regObj, _, stopWatch, err := ext.newVM(ctx)
	if stopWatch != nil {
		defer stopWatch()
	}
	if err != nil {
		return nil, err
	}

	manifest := domain.ExtractorManifest{
		APIVersion: int(getInt(regObj, "apiVersion")),
		ID:         getString(regObj, "id"),
		Name:       getString(regObj, "name"),
		Version:    getString(regObj, "version"),
	}
	if manifest.APIVersion != domain.CurrentPluginAPIVersion {
		return nil, &domain.PluginError{
			Code:    domain.ErrUnsupportedAPI,
			Message: fmt.Sprintf("extractor requires apiVersion %d, got %d", domain.CurrentPluginAPIVersion, manifest.APIVersion),
		}
	}
	if manifest.ID == "" {
		return nil, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: "extractor id is required"}
	}
	if _, ok := goja.AssertFunction(regObj.Get("match")); !ok {
		return nil, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: "extractor match(url) must be a function"}
	}
	if _, ok := goja.AssertFunction(regObj.Get("extract")); !ok {
		return nil, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: "extractor extract(source) must be a function"}
	}
	ext.manifest = manifest
	return ext, nil
}

func (e *JSExtractor) Manifest() domain.ExtractorManifest { return e.manifest }

// Match checks whether this extractor handles the given embed URL in an isolated VM.
func (e *JSExtractor) Match(ctx context.Context, rawURL string) bool {
	callCtx, cancel := context.WithTimeout(ctx, e.execTimeout)
	defer cancel()
	vm, regObj, _, stopWatch, err := e.newVM(callCtx)
	if stopWatch != nil {
		defer stopWatch()
	}
	if err != nil {
		return false
	}
	fn, ok := goja.AssertFunction(regObj.Get("match"))
	if !ok {
		return false
	}
	val, err := fn(regObj, vm.ToValue(rawURL))
	if err != nil {
		return false
	}
	return val.ToBoolean()
}

// Extract runs extract(source) in a fresh VM and returns concrete StreamSources.
func (e *JSExtractor) Extract(ctx context.Context, src domain.StreamSource) ([]domain.StreamSource, error) {
	callCtx, cancel := context.WithTimeout(ctx, e.execTimeout)
	defer cancel()
	vm, regObj, _, stopWatch, err := e.newVM(callCtx)
	if stopWatch != nil {
		defer stopWatch()
	}
	if err != nil {
		return nil, err
	}
	fn, ok := goja.AssertFunction(regObj.Get("extract"))
	if !ok {
		return nil, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: "missing extract function"}
	}
	val, err := fn(regObj, vm.ToValue(src))
	if err != nil {
		return nil, mapGojaErr(callCtx, err)
	}
	return decodeStreams(vm, val)
}

func (e *JSExtractor) newVM(ctx context.Context) (*goja.Runtime, *goja.Object, *LogBuffer, func(), error) {
	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	logs := &LogBuffer{}
	installBridges(ctx, vm, e.client, e.httpTimeout, logs)

	var registered *goja.Object
	extHelper := vm.NewObject()
	_ = extHelper.Set("register", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 || goja.IsUndefined(call.Arguments[0]) || goja.IsNull(call.Arguments[0]) {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrInvalidResponse, Message: "extractor.register requires an object"}))
		}
		registered = call.Arguments[0].ToObject(vm)
		return goja.Undefined()
	})
	_ = vm.Set("extractor", extHelper)

	stopWatch := watchContextInterrupt(ctx, vm)

	if _, err := vm.RunProgram(e.program); err != nil {
		stopWatch()
		return nil, nil, logs, nil, mapGojaErr(ctx, err)
	}
	if registered == nil {
		stopWatch()
		return nil, nil, logs, nil, &domain.PluginError{Code: domain.ErrInvalidResponse, Message: "extractor did not call extractor.register(...)"}
	}
	return vm, registered, logs, stopWatch, nil
}
