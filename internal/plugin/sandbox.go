package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/Zetyurko/mov-tui/internal/domain"
)

// SandboxOptions configures timeouts and SSRF policy for a compiled JS provider.
type SandboxOptions struct {
	ExecTimeout  time.Duration
	HTTPTimeout  time.Duration
	AllowPrivate bool
}

// JSProvider executes a compiled *goja.Program using a fresh VM per method call
// so concurrent calls (e.g. parallel GlobalSearch + details) are completely thread-safe.
type JSProvider struct {
	manifest    domain.PluginManifest
	program     *goja.Program
	client      *http.Client
	execTimeout time.Duration
	httpTimeout time.Duration

	logMu      sync.Mutex
	recentLogs []LogEntry
}

// CompileJSProvider compiles a JS provider script once and validates its manifest and apiVersion.
func CompileJSProvider(filename, source string, opts SandboxOptions) (*JSProvider, error) {
	if opts.ExecTimeout <= 0 {
		opts.ExecTimeout = 20 * time.Second
	}
	if opts.HTTPTimeout <= 0 || opts.HTTPTimeout >= opts.ExecTimeout {
		opts.HTTPTimeout = max(time.Second, opts.ExecTimeout-3*time.Second)
	}

	prog, err := goja.Compile(filename, source, true)
	if err != nil {
		return nil, &domain.PluginError{
			Code:    domain.ErrParseFailed,
			Message: fmt.Sprintf("compile plugin %s: %v", filename, err),
			Cause:   err,
		}
	}

	p := &JSProvider{
		program:     prog,
		client:      NewGuardedHTTPClient(opts.HTTPTimeout, opts.AllowPrivate),
		execTimeout: opts.ExecTimeout,
		httpTimeout: opts.HTTPTimeout,
	}

	ctx, cancel := context.WithTimeout(context.Background(), opts.ExecTimeout)
	defer cancel()
	vm, regObj, logs, stopWatch, err := p.newVM(ctx)
	if stopWatch != nil {
		defer stopWatch()
	}
	p.saveLogs(logs)
	if err != nil {
		return nil, err
	}

	manifest, err := parseProviderManifest(vm, regObj, opts.AllowPrivate)
	if err != nil {
		return nil, err
	}

	requiredFns := []string{"search", "getDetails", "getEpisodes", "getStreams"}
	if manifest.Capabilities.Home {
		requiredFns = append(requiredFns, "getHome")
	}
	for _, fnName := range requiredFns {
		if _, ok := goja.AssertFunction(regObj.Get(fnName)); !ok {
			return nil, &domain.PluginError{
				Code:    domain.ErrInvalidResponse,
				Message: fmt.Sprintf("plugin %q missing required function %s()", manifest.ID, fnName),
			}
		}
	}

	p.manifest = manifest
	return p, nil
}

func (p *JSProvider) Manifest() domain.PluginManifest {
	return p.manifest
}

// RecentLogs returns console output captured during the latest call.
func (p *JSProvider) RecentLogs() []LogEntry {
	p.logMu.Lock()
	defer p.logMu.Unlock()
	out := make([]LogEntry, len(p.recentLogs))
	copy(out, p.recentLogs)
	return out
}

func (p *JSProvider) saveLogs(buf *LogBuffer) {
	if buf == nil {
		return
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	entries := buf.Entries()
	if len(entries) > 200 {
		entries = entries[len(entries)-200:]
	}
	p.recentLogs = entries
}

func (p *JSProvider) GetHome(ctx context.Context, page string) (domain.PageResult[domain.MediaSummary], error) {
	if !p.manifest.Capabilities.Home {
		return domain.PageResult[domain.MediaSummary]{}, &domain.PluginError{
			Code:    domain.ErrNotFound,
			Message: fmt.Sprintf("plugin %q does not support getHome", p.manifest.ID),
		}
	}
	if page == "" {
		page = "1"
	}
	var out domain.PageResult[domain.MediaSummary]
	err := p.invoke(ctx, "getHome", func(vm *goja.Runtime, val goja.Value) error {
		decoded, err := decodeMediaPage(vm, val, p.manifest.ID)
		out = decoded
		return err
	}, page)
	return out, err
}

func (p *JSProvider) Search(ctx context.Context, query string, page string) (domain.PageResult[domain.MediaSummary], error) {
	if page == "" {
		page = "1"
	}
	var out domain.PageResult[domain.MediaSummary]
	err := p.invoke(ctx, "search", func(vm *goja.Runtime, val goja.Value) error {
		decoded, err := decodeMediaPage(vm, val, p.manifest.ID)
		out = decoded
		return err
	}, query, page)
	return out, err
}

func (p *JSProvider) GetDetails(ctx context.Context, mediaID string) (domain.MediaDetails, error) {
	var out domain.MediaDetails
	err := p.invoke(ctx, "getDetails", func(vm *goja.Runtime, val goja.Value) error {
		decoded, err := decodeMediaDetails(vm, val, p.manifest.ID, mediaID)
		out = decoded
		return err
	}, mediaID)
	return out, err
}

func (p *JSProvider) GetEpisodes(ctx context.Context, mediaID string, page string) (domain.PageResult[domain.Episode], error) {
	if page == "" {
		page = "1"
	}
	var out domain.PageResult[domain.Episode]
	err := p.invoke(ctx, "getEpisodes", func(vm *goja.Runtime, val goja.Value) error {
		decoded, err := decodeEpisodePage(vm, val)
		out = decoded
		return err
	}, mediaID, page)
	return out, err
}

func (p *JSProvider) GetStreams(ctx context.Context, mediaID string, episodeKey string) ([]domain.StreamSource, error) {
	var out []domain.StreamSource
	err := p.invoke(ctx, "getStreams", func(vm *goja.Runtime, val goja.Value) error {
		decoded, err := decodeStreams(vm, val)
		out = decoded
		return err
	}, mediaID, episodeKey)
	return out, err
}

func (p *JSProvider) invoke(ctx context.Context, method string, decode func(*goja.Runtime, goja.Value) error, args ...any) error {
	callCtx, cancel := context.WithTimeout(ctx, p.execTimeout)
	defer cancel()

	vm, regObj, logs, stopWatch, err := p.newVM(callCtx)
	if stopWatch != nil {
		defer stopWatch()
	}
	defer p.saveLogs(logs)
	if err != nil {
		return err
	}

	fn, ok := goja.AssertFunction(regObj.Get(method))
	if !ok {
		return &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: fmt.Sprintf("missing function %s()", method),
		}
	}

	jsArgs := make([]goja.Value, len(args))
	for i, a := range args {
		jsArgs[i] = vm.ToValue(a)
	}
	val, err := fn(regObj, jsArgs...)
	if err != nil {
		return mapGojaErr(callCtx, err)
	}
	return decode(vm, val)
}

func (p *JSProvider) newVM(ctx context.Context) (*goja.Runtime, *goja.Object, *LogBuffer, func(), error) {
	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	logs := &LogBuffer{}
	installBridges(ctx, vm, p.client, p.httpTimeout, logs)

	var registered *goja.Object
	pluginHelper := vm.NewObject()
	_ = pluginHelper.Set("register", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 || goja.IsUndefined(call.Arguments[0]) || goja.IsNull(call.Arguments[0]) {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrInvalidResponse, Message: "plugin.register requires an object"}))
		}
		registered = call.Arguments[0].ToObject(vm)
		return goja.Undefined()
	})
	_ = vm.Set("plugin", pluginHelper)

	stopWatch := watchContextInterrupt(ctx, vm)
	if _, err := vm.RunProgram(p.program); err != nil {
		stopWatch()
		return nil, nil, logs, nil, mapGojaErr(ctx, err)
	}
	if registered == nil {
		stopWatch()
		return nil, nil, logs, nil, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: "plugin did not call plugin.register({...})",
		}
	}
	return vm, registered, logs, stopWatch, nil
}

func watchContextInterrupt(ctx context.Context, vm *goja.Runtime) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt(ctx.Err())
		case <-done:
		}
	}()
	return func() {
		once.Do(func() { close(done) })
	}
}

func mapGojaErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var pErr *domain.PluginError
	if errors.As(err, &pErr) {
		return pErr
	}
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &domain.PluginError{
			Code:    domain.ErrTimeout,
			Message: "plugin execution timed out or was cancelled",
			Cause:   err,
		}
	}
	var exc *goja.Exception
	if errors.As(err, &exc) {
		val := exc.Value()
		if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
			if exported, ok := val.Export().(*domain.PluginError); ok {
				return exported
			}
			if obj, ok := val.(*goja.Object); ok {
				if getString(obj, "name") == "PluginError" {
					code := domain.ErrorCode(getString(obj, "code"))
					if code == "" {
						code = domain.ErrParseFailed
					}
					return &domain.PluginError{
						Code:    code,
						Message: getString(obj, "message"),
						Cause:   err,
					}
				}
			}
		}
		return &domain.PluginError{
			Code:    domain.ErrParseFailed,
			Message: exc.String(),
			Cause:   err,
		}
	}
	return &domain.PluginError{
		Code:    domain.ErrParseFailed,
		Message: err.Error(),
		Cause:   err,
	}
}

func parseProviderManifest(vm *goja.Runtime, obj *goja.Object, allowPrivate bool) (domain.PluginManifest, error) {
	apiVer := int(getInt(obj, "apiVersion"))
	if apiVer != domain.CurrentPluginAPIVersion {
		return domain.PluginManifest{}, &domain.PluginError{
			Code:    domain.ErrUnsupportedAPI,
			Message: fmt.Sprintf("plugin requires apiVersion %d, got %d", domain.CurrentPluginAPIVersion, apiVer),
		}
	}
	id := strings.TrimSpace(getString(obj, "id"))
	name := strings.TrimSpace(getString(obj, "name"))
	if id == "" || name == "" {
		return domain.PluginManifest{}, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: "plugin manifest requires non-empty id and name",
		}
	}

	caps := domain.PluginCapabilities{}
	if capVal := obj.Get("capabilities"); capVal != nil && !goja.IsUndefined(capVal) && !goja.IsNull(capVal) {
		capObj := capVal.ToObject(vm)
		if hv := capObj.Get("home"); hv != nil && !goja.IsUndefined(hv) && !goja.IsNull(hv) {
			caps.Home = hv.ToBoolean()
		}
	}

	return domain.PluginManifest{
		APIVersion:   apiVer,
		ID:           id,
		Name:         name,
		Version:      getString(obj, "version"),
		Lang:         getString(obj, "lang"),
		Categories:   getStringSlice(obj, "categories"),
		Capabilities: caps,
		AllowPrivate: allowPrivate,
	}, nil
}

func exportJSONDecode[T any](val goja.Value, label string) (T, error) {
	var zero T
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return zero, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: fmt.Sprintf("%s returned null or undefined", label),
		}
	}
	raw, err := json.Marshal(val.Export())
	if err != nil {
		return zero, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: fmt.Sprintf("%s failed serialization: %v", label, err),
			Cause:   err,
		}
	}
	if len(raw) == 0 || raw[0] != '{' && raw[0] != '[' {
		return zero, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: fmt.Sprintf("%s expected object or array, got %s", label, string(raw)),
		}
	}
	if err := json.Unmarshal(raw, &zero); err != nil {
		return zero, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: fmt.Sprintf("%s invalid shape: %v", label, err),
			Cause:   err,
		}
	}
	return zero, nil
}

func decodeMediaPage(_ *goja.Runtime, val goja.Value, providerID string) (domain.PageResult[domain.MediaSummary], error) {
	page, err := exportJSONDecode[domain.PageResult[domain.MediaSummary]](val, "page result")
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		if strings.TrimSpace(page.Items[i].ID) == "" || strings.TrimSpace(page.Items[i].Title) == "" {
			return page, &domain.PluginError{
				Code:    domain.ErrInvalidResponse,
				Message: fmt.Sprintf("item[%d] missing required id or title", i),
			}
		}
		page.Items[i].ProviderID = providerID
		if page.Items[i].MediaType == "" {
			page.Items[i].MediaType = domain.MediaOther
		}
	}
	return page, nil
}

func decodeMediaDetails(_ *goja.Runtime, val goja.Value, providerID, mediaID string) (domain.MediaDetails, error) {
	d, err := exportJSONDecode[domain.MediaDetails](val, "getDetails")
	if err != nil {
		return d, err
	}
	if strings.TrimSpace(d.Title) == "" {
		return d, &domain.PluginError{
			Code:    domain.ErrInvalidResponse,
			Message: "getDetails missing required title",
		}
	}
	if d.ID == "" {
		d.ID = mediaID
	}
	d.ProviderID = providerID
	if d.MediaType == "" {
		d.MediaType = domain.MediaOther
	}
	return d, nil
}

func decodeEpisodePage(_ *goja.Runtime, val goja.Value) (domain.PageResult[domain.Episode], error) {
	page, err := exportJSONDecode[domain.PageResult[domain.Episode]](val, "getEpisodes")
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		if strings.TrimSpace(page.Items[i].EpisodeKey) == "" {
			return page, &domain.PluginError{
				Code:    domain.ErrInvalidResponse,
				Message: fmt.Sprintf("episode[%d] missing required episodeKey", i),
			}
		}
		if page.Items[i].Title == "" {
			page.Items[i].Title = page.Items[i].EpisodeKey
		}
	}
	return page, nil
}

func decodeStreams(_ *goja.Runtime, val goja.Value) ([]domain.StreamSource, error) {
	streams, err := exportJSONDecode[[]domain.StreamSource](val, "getStreams")
	if err != nil {
		return nil, err
	}
	for i := range streams {
		if strings.TrimSpace(streams[i].URL) == "" {
			return nil, &domain.PluginError{
				Code:    domain.ErrInvalidResponse,
				Message: fmt.Sprintf("stream[%d] missing required url", i),
			}
		}
		if streams[i].Format == "" {
			streams[i].Format = "mp4"
		}
		streams[i] = normalizeQuality(streams[i])
	}
	return streams, nil
}

func getString(obj *goja.Object, key string) string {
	v := obj.Get(key)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	return v.String()
}

func getInt(obj *goja.Object, key string) int64 {
	v := obj.Get(key)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return 0
	}
	return v.ToInteger()
}

func getStringSlice(obj *goja.Object, key string) []string {
	v := obj.Get(key)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil
	}
	raw, ok := v.Export().([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
