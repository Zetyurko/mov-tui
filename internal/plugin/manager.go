package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zetyurko/mov-tui/internal/domain"
	"golang.org/x/sync/errgroup"
)

// Manager orchestrates loaded JS providers, JS extractors, and parallel GlobalSearch.
type Manager struct {
	mu            sync.RWMutex
	providers     map[string]domain.Provider
	order         []string
	extractors    *ExtractorRegistry
	concurrency   int
	langFilter    string
	aggCacheMu    sync.Mutex
	aggMatchCache map[aggMatchKey]aggMatchEntry
}

// NewManager initializes a plugin and extractor manager.
func NewManager(httpTimeout, execTimeout time.Duration, concurrency int, allowPrivateExtractors bool) *Manager {
	if concurrency <= 0 {
		concurrency = 4
	}
	return &Manager{
		providers:     make(map[string]domain.Provider),
		extractors:    NewExtractorRegistry(httpTimeout, execTimeout, allowPrivateExtractors),
		concurrency:   concurrency,
		aggMatchCache: make(map[aggMatchKey]aggMatchEntry),
	}
}

// SetConcurrency updates the parallel GlobalSearch worker bound safely.
func (m *Manager) SetConcurrency(concurrency int) {
	if concurrency <= 0 {
		concurrency = 4
	}
	m.mu.Lock()
	m.concurrency = concurrency
	m.mu.Unlock()
}

// SetLanguageFilter sets a comma-separated plugin language filter (empty = allow all).
func (m *Manager) SetLanguageFilter(filter string) {
	m.mu.Lock()
	m.langFilter = strings.TrimSpace(filter)
	m.mu.Unlock()
}

// MatchesLanguage reports whether pluginLang satisfies the configured comma-separated filter.
func MatchesLanguage(pluginLang, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" || f == "all" || f == "*" {
		return true
	}
	pl := strings.ToLower(strings.TrimSpace(pluginLang))
	if pl == "" {
		return true
	}
	for _, tok := range strings.Split(f, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if tok == "all" || tok == "*" || pl == tok || strings.HasPrefix(pl, tok+"-") {
			return true
		}
	}
	return false
}

// RegisterProvider adds a compiled provider to the active manager.
func (m *Manager) RegisterProvider(p domain.Provider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := p.Manifest().ID
	if _, exists := m.providers[id]; !exists {
		m.order = append(m.order, id)
	}
	m.providers[id] = p
}

// Reset clears all loaded providers and rebuilds the extractor registry.
func (m *Manager) Reset(httpTimeout, execTimeout time.Duration, allowPrivateExtractors bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers = make(map[string]domain.Provider)
	m.order = nil
	m.extractors = NewExtractorRegistry(httpTimeout, execTimeout, allowPrivateExtractors)
	m.aggCacheMu.Lock()
	m.aggMatchCache = make(map[aggMatchKey]aggMatchEntry)
	m.aggCacheMu.Unlock()
}

// LoadExtractorFile compiles and registers a JS extractor from disk.
func (m *Manager) LoadExtractorFile(path string, allowPrivate bool) (*JSExtractor, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.extractors.AddJSExtractor(string(src), allowPrivate)
}

// LoadPluginFile compiles and registers a JS provider from disk.
func (m *Manager) LoadPluginFile(path string, opts SandboxOptions) (*JSProvider, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p, err := CompileJSProvider(path, string(src), opts)
	if err != nil {
		return nil, err
	}
	m.RegisterProvider(p)
	return p, nil
}

// Get returns an active provider by ID.
func (m *Manager) Get(id string) (domain.Provider, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.providers[id]
	return p, ok
}

// List returns active providers matching LanguageFilter in registration order (sorted by name).
func (m *Manager) List() []domain.Provider {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Provider, 0, len(m.order))
	for _, id := range m.order {
		if p, ok := m.providers[id]; ok {
			if MatchesLanguage(p.Manifest().Lang, m.langFilter) {
				out = append(out, p)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		_, aggI := out[i].(AggregateProvider)
		_, aggJ := out[j].(AggregateProvider)
		if aggI != aggJ {
			return aggI
		}
		return out[i].Manifest().Name < out[j].Manifest().Name
	})
	return out
}

// IsAggregator reports whether providerID is a registered AggregateProvider.
func (m *Manager) IsAggregator(providerID string) bool {
	p, ok := m.Get(providerID)
	if !ok {
		return false
	}
	_, isAgg := p.(AggregateProvider)
	return isAgg
}

// SyncBuiltinAggregators registers or removes built-in aggregators based on active provider categories.
func (m *Manager) SyncBuiltinAggregators(httpTimeout time.Duration) {
	m.mu.Lock()
	hasAnime := false
	hasMedia := false
	for _, p := range m.providers {
		if _, isAgg := p.(AggregateProvider); isAgg {
			continue
		}
		canStream := true
		if sp, ok := p.(*StremioProvider); ok && !sp.SupportsStream() {
			canStream = false
		}
		for _, c := range p.Manifest().Categories {
			lc := strings.ToLower(strings.TrimSpace(c))
			if lc == "anime" {
				hasAnime = true
			}
			if canStream && (lc == "movie" || lc == "series" || lc == "drama") {
				hasMedia = true
			}
		}
	}
	syncOne := func(id string, active bool, create func() AggregateProvider) {
		_, exists := m.providers[id]
		if active && !exists {
			m.order = append(m.order, id)
			m.providers[id] = create()
		} else if !active && exists {
			delete(m.providers, id)
			filtered := make([]string, 0, len(m.order))
			for _, oid := range m.order {
				if oid != id {
					filtered = append(filtered, oid)
				}
			}
			m.order = filtered
		}
	}
	syncOne(mediaAggID, hasMedia, func() AggregateProvider { return NewMediaAggregator(httpTimeout) })
	syncOne(animeAggID, hasAnime, func() AggregateProvider { return NewAnimeAggregator(httpTimeout) })
	m.mu.Unlock()
}

// GlobalSearch queries all active providers concurrently with bounded parallelism.
// Individual provider errors are captured inside SearchGroup.Error without aborting peers.
func (m *Manager) GlobalSearch(ctx context.Context, query string, page string) []domain.SearchGroup {
	providers := m.List()
	results := make([]domain.SearchGroup, len(providers))

	m.mu.RLock()
	conc := m.concurrency
	m.mu.RUnlock()
	if conc <= 0 {
		conc = 4
	}

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(conc)

	for i, p := range providers {
		i, p := i, p
		g.Go(func() error {
			mf := p.Manifest()
			res, err := p.Search(gCtx, query, page)
			grp := domain.SearchGroup{
				ProviderID:   mf.ID,
				ProviderName: mf.Name,
				Items:        res.Items,
				NextPage:     res.NextPage,
			}
			if err != nil {
				var pErr *domain.PluginError
				if errors.As(err, &pErr) {
					grp.Error = pErr
				} else {
					grp.Error = &domain.PluginError{
						Code:    domain.ErrNetwork,
						Message: err.Error(),
						Cause:   err,
					}
				}
			}
			results[i] = grp
			return nil
		})
	}
	_ = g.Wait()
	return results
}

// ResolveStreams queries getStreams(mediaID, episodeKey) and expands embed/HLS streams,
// dropping broken embed candidates before returning playable options.
func (m *Manager) ResolveStreams(ctx context.Context, providerID, mediaID, episodeKey string) ([]domain.StreamSource, []string, error) {
	return m.ResolveStreamsForMedia(ctx, providerID, domain.MediaDetails{ID: mediaID}, domain.Episode{EpisodeKey: episodeKey})
}

// ResolveStreamsForMedia resolves streams from providerID and automatically routes
// catalog-only Stremio addons (e.g. Cinemeta/TMDB) to all active Stremio stream addons.
func (m *Manager) ResolveStreamsForMedia(ctx context.Context, providerID string, det domain.MediaDetails, ep domain.Episode) ([]domain.StreamSource, []string, error) {
	p, ok := m.Get(providerID)
	if !ok {
		return nil, nil, fmt.Errorf("provider %q is not loaded", providerID)
	}
	if _, isAgg := p.(AggregateProvider); isAgg {
		return m.ResolveStreamsProgressive(ctx, providerID, det, ep, nil)
	}

	m.mu.RLock()
	ext := m.extractors
	m.mu.RUnlock()

	sp, isStremio := p.(*StremioProvider)
	if !isStremio {
		raw, err := p.GetStreams(ctx, det.ID, ep.EpisodeKey)
		if err != nil {
			return nil, nil, err
		}
		resolved, warnings := ext.ResolveStreams(ctx, raw)
		return resolved, warnings, nil
	}

	var primaryErr error
	if sp.SupportsStream() {
		raw, err := sp.GetStreams(ctx, det.ID, ep.EpisodeKey)
		if err == nil && len(raw) > 0 {
			resolved, warnings := ext.ResolveStreams(ctx, raw)
			return resolved, warnings, nil
		}
		primaryErr = err
	}

	// Route across active companion Stremio stream addons (e.g. when browsing via Cinemeta).
	compRaw, compWarnings, compErr := m.resolveCompanionStremioStreams(ctx, sp, det, ep)
	if len(compRaw) > 0 {
		if primaryErr != nil {
			compWarnings = append(compWarnings, fmt.Sprintf("%s: %v", sp.Manifest().Name, primaryErr))
		}
		resolved, extWarnings := ext.ResolveStreams(ctx, compRaw)
		compWarnings = append(compWarnings, extWarnings...)
		return resolved, compWarnings, nil
	}
	if primaryErr != nil {
		return nil, nil, primaryErr
	}
	if compErr != nil {
		return nil, nil, compErr
	}
	if !sp.SupportsStream() {
		return nil, nil, &domain.PluginError{
			Code:    domain.ErrNotFound,
			Message: fmt.Sprintf("addon %q hanya menyediakan katalog/metadata (tanpa stream). Tambahkan Stremio stream addon di tab Repos [a]", sp.Manifest().Name),
		}
	}
	return nil, nil, nil
}

func (m *Manager) resolveCompanionStremioStreams(ctx context.Context, primary *StremioProvider, det domain.MediaDetails, ep domain.Episode) ([]domain.StreamSource, []string, error) {
	mType, rawID := splitStremioID(det.ID, primary.rawManifest.Types)
	if mType == "" || (det.MediaType != "" && !strings.Contains(det.ID, "|")) {
		if mt := string(det.MediaType); mt != "" {
			mType = mapToStremioType(mt)
		}
	}
	videoID := rawID
	if k := strings.TrimSpace(ep.EpisodeKey); k != "" && k != "main" {
		_, epRaw := splitStremioID(k, primary.rawManifest.Types)
		videoID = epRaw
	}
	var candidateIDs []string
	appendCandidate := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		for _, existing := range candidateIDs {
			if existing == id {
				return
			}
		}
		candidateIDs = append(candidateIDs, id)
	}
	if strings.HasPrefix(videoID, "tt") {
		appendCandidate(videoID)
	}
	if imdb := strings.TrimSpace(det.IMDbID); imdb != "" {
		imdbEp := imdb
		if strings.EqualFold(mType, "series") || ep.SeasonNum > 0 || ep.EpisodeNum > 0 {
			if ep.SeasonNum == 0 && ep.EpisodeNum > 0 {
				imdbEp = fmt.Sprintf("%s:0:%d", imdb, ep.EpisodeNum)
			} else {
				imdbEp = fmt.Sprintf("%s:%d:%d", imdb, max(1, ep.SeasonNum), max(1, ep.EpisodeNum))
			}
		}
		appendCandidate(imdbEp)
	}
	appendCandidate(videoID)

	type targetCall struct {
		prov    *StremioProvider
		videoID string
	}
	var calls []targetCall
	for _, other := range m.List() {
		osp, ok := other.(*StremioProvider)
		if !ok || osp == primary || !osp.SupportsStream() {
			continue
		}
		for _, cid := range candidateIDs {
			if osp.SupportsStreamTarget(mType, cid) {
				calls = append(calls, targetCall{prov: osp, videoID: cid})
				break
			}
		}
	}
	if len(calls) == 0 {
		return nil, nil, nil
	}

	type callResult struct {
		streams []domain.StreamSource
		warn    string
		err     error
	}
	results := make([]callResult, len(calls))
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(m.concurrency)
	for i, c := range calls {
		i, c := i, c
		g.Go(func() error {
			streams, err := c.prov.GetStreams(gCtx, encodeStremioID(mType, c.videoID), c.videoID)
			if err != nil {
				results[i] = callResult{
					warn: fmt.Sprintf("%s: %v", c.prov.Manifest().Name, err),
					err:  err,
				}
				return nil
			}
			results[i] = callResult{streams: streams}
			return nil
		})
	}
	_ = g.Wait()

	var all []domain.StreamSource
	var warnings []string
	var firstErr error
	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			if r.warn != "" {
				warnings = append(warnings, r.warn)
			}
			continue
		}
		all = append(all, r.streams...)
	}
	if len(all) == 0 && firstErr != nil {
		return nil, warnings, firstErr
	}
	return all, warnings, nil
}

// ResolveStreamsProgressive resolves streams for providerID, fanning out concurrently across
// matching category providers when providerID is an AggregateProvider and emitting incremental events.
func (m *Manager) ResolveStreamsProgressive(
	ctx context.Context,
	providerID string,
	det domain.MediaDetails,
	ep domain.Episode,
	onEvent func(StreamProgressEvent),
) ([]domain.StreamSource, []string, error) {
	p, ok := m.Get(providerID)
	if !ok {
		return nil, nil, fmt.Errorf("provider %q is not loaded", providerID)
	}
	agg, isAgg := p.(AggregateProvider)
	if !isAgg {
		streams, warnings, err := m.ResolveStreamsForMedia(ctx, providerID, det, ep)
		if onEvent != nil {
			onEvent(StreamProgressEvent{
				ProviderID:   providerID,
				ProviderName: p.Manifest().Name,
				Completed:    1,
				Total:        1,
				Streams:      streams,
				Err:          err,
				Done:         true,
			})
		}
		return streams, warnings, err
	}

	spec := agg.AggregatorSpec()
	var targets []domain.Provider
	for _, cand := range m.List() {
		if _, candAgg := cand.(AggregateProvider); candAgg {
			continue
		}
		if sp, ok := cand.(*StremioProvider); ok && !sp.SupportsStream() {
			continue
		}
		cats := cand.Manifest().Categories
		if !spec.matchesCategories(cats) {
			continue
		}
		if det.MediaType == domain.MediaMovie && isDramaOnlyCategories(cats) && !isAsianDramaLang(det.OriginalLang) {
			continue
		}
		targets = append(targets, cand)
	}
	total := len(targets)
	if onEvent != nil {
		onEvent(StreamProgressEvent{
			Completed: 0,
			Total:     total,
		})
	}
	if total == 0 {
		if onEvent != nil {
			onEvent(StreamProgressEvent{Completed: 0, Total: 0, Done: true})
		}
		return nil, nil, &domain.PluginError{
			Code:    domain.ErrNotFound,
			Message: fmt.Sprintf("Tidak ada plugin kategori %q yang aktif", spec.Category),
		}
	}

	m.mu.RLock()
	ext := m.extractors
	m.mu.RUnlock()

	queryTitles := buildAggregateQueryTitles(det.Title, agg.AltTitles(det.ID))

	var (
		resMu      sync.Mutex
		eventMu    sync.Mutex
		completed  int
		allStreams []domain.StreamSource
		warnings   []string
		wg         sync.WaitGroup
	)
	sem := make(chan struct{}, max(8, total))
	for _, target := range targets {
		target := target
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			tCtx, cancel := context.WithTimeout(ctx, aggTargetTimeout)
			defer cancel()

			mf := target.Manifest()
			tagged, err := m.resolveSingleAggTarget(tCtx, ext, target, det, ep, queryTitles)

			resMu.Lock()
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: %v", shortProviderName(mf.Name), err))
			} else if len(tagged) > 0 {
				allStreams = append(allStreams, tagged...)
			}
			resMu.Unlock()

			eventMu.Lock()
			completed++
			curDone := completed
			if onEvent != nil && ctx.Err() == nil {
				onEvent(StreamProgressEvent{
					ProviderID:   mf.ID,
					ProviderName: shortProviderName(mf.Name),
					Completed:    curDone,
					Total:        total,
					Streams:      tagged,
					Err:          err,
					Done:         false,
				})
			}
			eventMu.Unlock()
		}()
	}
	wg.Wait()

	if onEvent != nil {
		onEvent(StreamProgressEvent{
			Completed: completed,
			Total:     total,
			Done:      true,
		})
	}
	if len(allStreams) == 0 && ctx.Err() != nil {
		return nil, warnings, ctx.Err()
	}
	return allStreams, warnings, nil
}

func providerMatchesCategory(cats []string, target string) bool {
	want := strings.ToLower(strings.TrimSpace(target))
	if want == "" {
		return true
	}
	for _, c := range cats {
		if strings.ToLower(strings.TrimSpace(c)) == want {
			return true
		}
	}
	return false
}

func buildAggregateQueryTitles(primary string, alts []string) []string {
	seen := make(map[string]struct{}, 1+len(alts))
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	add(primary)
	for _, a := range alts {
		add(a)
	}
	return out
}

func (m *Manager) resolveSingleAggTarget(
	ctx context.Context,
	ext *ExtractorRegistry,
	target domain.Provider,
	det domain.MediaDetails,
	ep domain.Episode,
	queryTitles []string,
) ([]domain.StreamSource, error) {
	mf := target.Manifest()
	epNum := ep.EpisodeNum
	if epNum <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(ep.EpisodeKey)); err == nil && n > 0 {
			epNum = n
		}
	}

	// Fast path 1: Stremio stream addons (Torrentio, NoTorrent, etc.) routed directly by IMDb/videoID.
	if sp, ok := target.(*StremioProvider); ok {
		mType, candIDs := stremioTargetVideoIDs(det, ep)
		var chosenID string
		for _, cid := range candIDs {
			if sp.SupportsStreamTarget(mType, cid) {
				chosenID = cid
				break
			}
		}
		if chosenID == "" {
			return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "unsupported target id"}
		}
		raw, err := sp.GetStreams(ctx, encodeStremioID(mType, chosenID), chosenID)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "no streams"}
		}
		resolved := raw
		if ext != nil {
			resolved, _ = ext.ResolveStreams(ctx, raw)
		}
		if len(resolved) == 0 {
			return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "no playable streams"}
		}
		return tagAggregatedStreams(mf.Name, ep, resolved), nil
	}

	var targetMediaID string
	var targetEpKey string

	// Fast path 2: plugins keyed directly by numeric AniList ID, TMDB ID, or aggregate media metadata.
	fastRouted := false
	if usesDirectAniListID(mf.ID) && isNumericID(det.ID) {
		if strings.EqualFold(strings.TrimSpace(mf.ID), "megaplay") && det.MALID > 0 {
			targetMediaID = "mal:" + strconv.Itoa(det.MALID)
		} else {
			targetMediaID = strings.TrimSpace(det.ID)
		}
		if epNum > 0 {
			targetEpKey = strconv.Itoa(epNum)
		} else {
			targetEpKey = strings.TrimSpace(ep.EpisodeKey)
		}
		fastRouted = true
	} else if tmdbMediaID, tmdbEpKey, ok := formatTMDBAggTarget(det, ep); ok && usesDirectTMDBID(mf.ID) {
		targetMediaID = tmdbMediaID
		targetEpKey = tmdbEpKey
		fastRouted = true
	} else if usesDirectMediaMeta(mf.ID) {
		metaID, metaEpKey, ok, skip := formatDirectMediaMetaTarget(mf.ID, det, ep)
		if skip {
			return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "media type not supported"}
		}
		if ok {
			targetMediaID = metaID
			targetEpKey = metaEpKey
			fastRouted = true
		}
	}
	if !fastRouted {
		cacheKey := aggMatchKey{targetProviderID: mf.ID, aggMediaID: det.ID}
		var (
			matchedID string
			episodes  []domain.Episode
			cachedOK  bool
		)
		m.aggCacheMu.Lock()
		if entry, ok := m.aggMatchCache[cacheKey]; ok && time.Since(entry.fetchedAt) < aggMatchCacheTTL {
			matchedID = entry.matchedID
			episodes = append([]domain.Episode(nil), entry.episodes...)
			cachedOK = true
		}
		m.aggCacheMu.Unlock()

		if !cachedOK {
			var candidates []domain.MediaSummary
			seenIDs := make(map[string]struct{})
			tried := 0
			for _, q := range queryTitles {
				if tried >= 3 {
					break
				}
				if strings.TrimSpace(q) == "" {
					continue
				}
				tried++
				res, err := target.Search(ctx, q, "1")
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					continue
				}
				for _, it := range res.Items {
					if _, dup := seenIDs[it.ID]; dup {
						continue
					}
					seenIDs[it.ID] = struct{}{}
					candidates = append(candidates, it)
				}
				// Stop searching more alt titles if we already found a strong match.
				if bestScoreForCandidates(queryTitles, det.Year, candidates) >= 0.85 {
					break
				}
			}
			var bestCand domain.MediaSummary
			bestScore := 0.0
			for _, cand := range candidates {
				sc := scoreTitleMatch(queryTitles, det.Year, cand)
				if det.MediaType == domain.MediaMovie || det.MediaType == domain.MediaSeries {
					if cand.MediaType == det.MediaType {
						sc += 0.08
					} else if (cand.MediaType == domain.MediaMovie || cand.MediaType == domain.MediaSeries) && cand.MediaType != det.MediaType {
						sc -= 0.25
					}
				}
				if sc > bestScore {
					bestScore = sc
					bestCand = cand
				}
			}
			if bestScore < 0.60 || strings.TrimSpace(bestCand.ID) == "" {
				return nil, fmt.Errorf("no matching title (best=%.2f)", bestScore)
			}
			matchedID = bestCand.ID

			epRes, err := target.GetEpisodes(ctx, matchedID, "1")
			if err != nil {
				return nil, err
			}
			episodes = append([]domain.Episode(nil), epRes.Items...)
			if epRes.NextPage != "" && len(episodes) > 0 {
				if _, ok := matchEpisode(episodes, ep); !ok {
					if epRes2, err2 := target.GetEpisodes(ctx, matchedID, epRes.NextPage); err2 == nil {
						episodes = append(episodes, epRes2.Items...)
					}
				}
			}
			m.aggCacheMu.Lock()
			m.aggMatchCache[cacheKey] = aggMatchEntry{
				matchedID: matchedID,
				episodes:  append([]domain.Episode(nil), episodes...),
				fetchedAt: time.Now(),
			}
			m.aggCacheMu.Unlock()
		}

		matchedEp, ok := matchEpisode(episodes, ep)
		if !ok {
			return nil, fmt.Errorf("episode %d not found", max(1, epNum))
		}
		targetMediaID = matchedID
		targetEpKey = matchedEp.EpisodeKey
	}

	raw, err := target.GetStreams(ctx, targetMediaID, targetEpKey)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "no streams"}
	}
	resolved := raw
	if ext != nil {
		resolved, _ = ext.ResolveStreams(ctx, raw)
	}
	if len(resolved) == 0 {
		return nil, &domain.PluginError{Code: domain.ErrNotFound, Message: "no playable streams"}
	}
	return tagAggregatedStreams(mf.Name, ep, resolved), nil
}

func bestScoreForCandidates(queryTitles []string, year int, cands []domain.MediaSummary) float64 {
	best := 0.0
	for _, c := range cands {
		if sc := scoreTitleMatch(queryTitles, year, c); sc > best {
			best = sc
		}
	}
	return best
}
