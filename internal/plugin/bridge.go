package plugin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/dop251/goja"
	"github.com/Zetyurko/mov-tui/internal/domain"
)

const (
	maxResponseBytes = 10 << 20 // 10 MiB
	maxRedirects     = 5
)

var (
	// ErrPrivateAddr is returned when an outbound connection resolves to a blocked IP range.
	ErrPrivateAddr = errors.New("connection to private or loopback address blocked by SSRF guard")
	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
	resRegex       = regexp.MustCompile(`(\d+)x(\d+)`)
)

// LogEntry records a console message emitted by a JS plugin or extractor.
type LogEntry struct {
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
}

// LogBuffer collects console output safely for a single execution.
type LogBuffer struct {
	mu      sync.Mutex
	entries []LogEntry
}

func (b *LogBuffer) Add(level, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = append(b.entries, LogEntry{
		Level:   level,
		Message: msg,
		Time:    time.Now().UTC(),
	})
}

func (b *LogBuffer) Entries() []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]LogEntry, len(b.entries))
	copy(out, b.entries)
	return out
}

// isBlockedAddr reports whether ip (unmapped) belongs to loopback, private, link-local,
// multicast, unspecified, or CGNAT (100.64.0.0/10) ranges.
func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	u := addr.Unmap()
	if u.IsUnspecified() || u.IsLoopback() || u.IsPrivate() ||
		u.IsLinkLocalUnicast() || u.IsLinkLocalMulticast() || u.IsMulticast() {
		return true
	}
	if cgnatPrefix.Contains(u) {
		return true
	}
	return false
}

// NewGuardedHTTPClient creates an HTTP client whose Dialer.Control enforces SSRF rules
// on the exact resolved IP before connect(2), with Proxy disabled.
func NewGuardedHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if !allowPrivate && isBlockedAddr(addr) {
				return ErrPrivateAddr
			}
			return nil
		},
	}

	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		Proxy:                 nil, // Never silently bypass Dialer.Control via HTTP_PROXY.
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			return nil
		},
	}
}

func installBridges(ctx context.Context, vm *goja.Runtime, client *http.Client, httpTimeout time.Duration, logs *LogBuffer) {
	// PluginError(code, message) constructor
	_ = vm.Set("PluginError", func(call goja.ConstructorCall) *goja.Object {
		code := call.Argument(0).String()
		msg := call.Argument(1).String()
		obj := call.This
		_ = obj.Set("name", "PluginError")
		_ = obj.Set("code", code)
		_ = obj.Set("message", msg)
		return nil
	})

	// console.*
	consoleObj := vm.NewObject()
	logFn := func(level string) func(goja.FunctionCall) goja.Value {
		return func(call goja.FunctionCall) goja.Value {
			parts := make([]string, len(call.Arguments))
			for i, arg := range call.Arguments {
				parts[i] = arg.String()
			}
			logs.Add(level, strings.Join(parts, " "))
			return goja.Undefined()
		}
	}
	_ = consoleObj.Set("log", logFn("info"))
	_ = consoleObj.Set("warn", logFn("warn"))
	_ = consoleObj.Set("error", logFn("error"))
	_ = vm.Set("console", consoleObj)

	// http.get / http.post (synchronous, context-bound)
	httpObj := vm.NewObject()
	doHTTP := func(method string, call goja.FunctionCall) goja.Value {
		rawURL := strings.TrimSpace(call.Argument(0).String())
		if rawURL == "" {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrNetwork, Message: "http url is required"}))
		}
		var reqHeaders map[string]string
		var reqBody string
		var reqBodyBytes []byte
		var hasBodyBase64 bool
		reqTimeout := httpTimeout

		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Arguments[1]) && !goja.IsNull(call.Arguments[1]) {
			optsObj := call.Arguments[1].ToObject(vm)
			if hv := optsObj.Get("headers"); hv != nil && !goja.IsUndefined(hv) && !goja.IsNull(hv) {
				reqHeaders = toStringMap(vm, hv)
			}
			if bv := optsObj.Get("body"); bv != nil && !goja.IsUndefined(bv) && !goja.IsNull(bv) {
				reqBody = bv.String()
			}
			if b64v := optsObj.Get("bodyBase64"); b64v != nil && !goja.IsUndefined(b64v) && !goja.IsNull(b64v) {
				s := strings.TrimSpace(b64v.String())
				if s != "" {
					decoded, err := decodeFlexibleBase64(s)
					if err != nil {
						panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrParseFailed, Message: "invalid bodyBase64: " + err.Error(), Cause: err}))
					}
					reqBodyBytes = decoded
					hasBodyBase64 = true
				}
			}
			if tv := optsObj.Get("timeoutMs"); tv != nil && !goja.IsUndefined(tv) && !goja.IsNull(tv) {
				ms := tv.ToInteger()
				if ms > 0 {
					d := time.Duration(ms) * time.Millisecond
					if d < reqTimeout {
						reqTimeout = d
					}
				}
			}
		}

		reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
		defer cancel()

		var bodyReader io.Reader
		if hasBodyBase64 {
			bodyReader = bytes.NewReader(reqBodyBytes)
		} else if reqBody != "" {
			bodyReader = strings.NewReader(reqBody)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, rawURL, bodyReader)
		if err != nil {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}))
		}
		req.Header.Set("User-Agent", "mov-tui/1.0")
		for k, v := range reqHeaders {
			req.Header.Set(k, v)
		}

		resp, err := client.Do(req)
		if err != nil {
			code := domain.ErrNetwork
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				code = domain.ErrTimeout
			}
			panic(vm.NewGoError(&domain.PluginError{Code: code, Message: err.Error(), Cause: err}))
		}
		defer resp.Body.Close()

		limited := io.LimitReader(resp.Body, maxResponseBytes)
		rawBytes, err := io.ReadAll(limited)
		if err != nil {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrNetwork, Message: err.Error(), Cause: err}))
		}

		hdrs := make(map[string]string, len(resp.Header))
		for k, vs := range resp.Header {
			if len(vs) > 0 {
				hdrs[strings.ToLower(k)] = vs[0]
			}
		}
		bodyStr := string(rawBytes)
		finalURL := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
		}

		resObj := vm.NewObject()
		_ = resObj.Set("status", resp.StatusCode)
		_ = resObj.Set("headers", hdrs)
		_ = resObj.Set("setCookies", resp.Header.Values("Set-Cookie"))
		_ = resObj.Set("body", bodyStr)
		_ = resObj.Set("finalUrl", finalURL)
		_ = resObj.Set("bodyBase64", func(goja.FunctionCall) goja.Value {
			return vm.ToValue(base64.StdEncoding.EncodeToString(rawBytes))
		})
		_ = resObj.Set("json", func(goja.FunctionCall) goja.Value {
			var parsed any
			if err := json.Unmarshal(rawBytes, &parsed); err != nil {
				panic(vm.NewGoError(&domain.PluginError{
					Code:    domain.ErrParseFailed,
					Message: fmt.Sprintf("invalid json response: %v", err),
					Cause:   err,
				}))
			}
			return vm.ToValue(parsed)
		})
		return resObj
	}
	_ = httpObj.Set("get", func(call goja.FunctionCall) goja.Value { return doHTTP(http.MethodGet, call) })
	_ = httpObj.Set("post", func(call goja.FunctionCall) goja.Value { return doHTTP(http.MethodPost, call) })
	_ = vm.Set("http", httpObj)

	// html.parse(str)
	htmlObj := vm.NewObject()
	_ = htmlObj.Set("parse", func(call goja.FunctionCall) goja.Value {
		raw := call.Argument(0).String()
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
		if err != nil {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrParseFailed, Message: err.Error(), Cause: err}))
		}
		return wrapSelection(vm, doc.Selection)
	})
	_ = vm.Set("html", htmlObj)

	// crypto helpers
	cryptoObj := vm.NewObject()
	_ = cryptoObj.Set("base64Encode", func(call goja.FunctionCall) goja.Value {
		return vm.ToValue(base64.StdEncoding.EncodeToString([]byte(call.Argument(0).String())))
	})
	_ = cryptoObj.Set("base64Decode", func(call goja.FunctionCall) goja.Value {
		b, err := base64.StdEncoding.DecodeString(call.Argument(0).String())
		if err != nil {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrParseFailed, Message: err.Error(), Cause: err}))
		}
		return vm.ToValue(string(b))
	})
	_ = cryptoObj.Set("md5", func(call goja.FunctionCall) goja.Value {
		sum := md5.Sum([]byte(call.Argument(0).String()))
		return vm.ToValue(hex.EncodeToString(sum[:]))
	})
	_ = cryptoObj.Set("sha256", func(call goja.FunctionCall) goja.Value {
		sum := sha256.Sum256([]byte(call.Argument(0).String()))
		return vm.ToValue(hex.EncodeToString(sum[:]))
	})
	_ = cryptoObj.Set("hmacSha256", func(call goja.FunctionCall) goja.Value {
		mac := hmac.New(sha256.New, []byte(call.Argument(0).String()))
		mac.Write([]byte(call.Argument(1).String()))
		return vm.ToValue(hex.EncodeToString(mac.Sum(nil)))
	})
	_ = cryptoObj.Set("aesCbcDecrypt", func(call goja.FunctionCall) goja.Value {
		plain, err := aesCBCDecrypt(call.Argument(0).String(), call.Argument(1).String(), call.Argument(2).String())
		if err != nil {
			panic(vm.NewGoError(&domain.PluginError{Code: domain.ErrParseFailed, Message: err.Error(), Cause: err}))
		}
		return vm.ToValue(plain)
	})
	_ = vm.Set("crypto", cryptoObj)

	// url helpers
	urlObj := vm.NewObject()
	_ = urlObj.Set("encode", func(call goja.FunctionCall) goja.Value {
		return vm.ToValue(url.QueryEscape(call.Argument(0).String()))
	})
	_ = urlObj.Set("decode", func(call goja.FunctionCall) goja.Value {
		s, err := url.QueryUnescape(call.Argument(0).String())
		if err != nil {
			return vm.ToValue(call.Argument(0).String())
		}
		return vm.ToValue(s)
	})
	_ = urlObj.Set("resolve", func(call goja.FunctionCall) goja.Value {
		return vm.ToValue(resolveURL(call.Argument(0).String(), call.Argument(1).String()))
	})
	_ = vm.Set("url", urlObj)

	// m3u8.parse(text, baseUrl)
	m3u8Obj := vm.NewObject()
	_ = m3u8Obj.Set("parse", func(call goja.FunctionCall) goja.Value {
		parsed := ParseM3U8(call.Argument(0).String(), call.Argument(1).String())
		return vm.ToValue(parsed)
	})
	_ = vm.Set("m3u8", m3u8Obj)
}

func wrapSelection(vm *goja.Runtime, sel *goquery.Selection) goja.Value {
	obj := vm.NewObject()
	_ = obj.Set("length", sel.Length())
	_ = obj.Set("select", func(call goja.FunctionCall) goja.Value {
		return wrapSelection(vm, sel.Find(call.Argument(0).String()))
	})
	_ = obj.Set("selectFirst", func(call goja.FunctionCall) goja.Value {
		first := sel.Find(call.Argument(0).String()).First()
		if first.Length() == 0 {
			return goja.Null()
		}
		return wrapSelection(vm, first)
	})
	_ = obj.Set("first", func(goja.FunctionCall) goja.Value {
		if sel.Length() == 0 {
			return goja.Null()
		}
		return wrapSelection(vm, sel.First())
	})
	_ = obj.Set("get", func(call goja.FunctionCall) goja.Value {
		idx := int(call.Argument(0).ToInteger())
		if idx < 0 || idx >= sel.Length() {
			return goja.Null()
		}
		return wrapSelection(vm, sel.Eq(idx))
	})
	_ = obj.Set("text", func(goja.FunctionCall) goja.Value {
		return vm.ToValue(strings.TrimSpace(sel.Text()))
	})
	_ = obj.Set("html", func(goja.FunctionCall) goja.Value {
		h, _ := sel.Html()
		return vm.ToValue(h)
	})
	_ = obj.Set("attr", func(call goja.FunctionCall) goja.Value {
		v, ok := sel.Attr(call.Argument(0).String())
		if !ok {
			return goja.Null()
		}
		return vm.ToValue(v)
	})
	_ = obj.Set("each", func(call goja.FunctionCall) goja.Value {
		fn, ok := goja.AssertFunction(call.Argument(0))
		if !ok {
			return goja.Undefined()
		}
		sel.Each(func(i int, s *goquery.Selection) {
			_, _ = fn(goja.Undefined(), wrapSelection(vm, s), vm.ToValue(i))
		})
		return goja.Undefined()
	})
	_ = obj.Set("map", func(call goja.FunctionCall) goja.Value {
		fn, ok := goja.AssertFunction(call.Argument(0))
		if !ok {
			return vm.ToValue([]any{})
		}
		out := make([]any, 0, sel.Length())
		sel.Each(func(i int, s *goquery.Selection) {
			v, err := fn(goja.Undefined(), wrapSelection(vm, s), vm.ToValue(i))
			if err == nil {
				out = append(out, v.Export())
			}
		})
		return vm.ToValue(out)
	})
	return obj
}

func toStringMap(vm *goja.Runtime, v goja.Value) map[string]string {
	out := make(map[string]string)
	obj := v.ToObject(vm)
	for _, k := range obj.Keys() {
		val := obj.Get(k)
		if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
			out[k] = val.String()
		}
	}
	return out
}

func aesCBCDecrypt(cipherB64, keyStr, ivStr string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher([]byte(keyStr))
	if err != nil {
		return "", err
	}
	iv := []byte(ivStr)
	if len(iv) != block.BlockSize() {
		return "", fmt.Errorf("invalid iv length %d", len(iv))
	}
	if len(raw) == 0 || len(raw)%block.BlockSize() != 0 {
		return "", fmt.Errorf("invalid ciphertext length %d", len(raw))
	}
	mode := cipher.NewCBCDecrypter(block, iv)
	dst := make([]byte, len(raw))
	mode.CryptBlocks(dst, raw)

	// PKCS7 unpad
	pad := int(dst[len(dst)-1])
	if pad <= 0 || pad > block.BlockSize() || pad > len(dst) {
		return "", errors.New("invalid pkcs7 padding")
	}
	for i := len(dst) - pad; i < len(dst); i++ {
		if int(dst[i]) != pad {
			return "", errors.New("corrupt pkcs7 padding")
		}
	}
	return string(dst[:len(dst)-pad]), nil
}

func resolveURL(baseStr, relStr string) string {
	base, err := url.Parse(baseStr)
	if err != nil {
		return relStr
	}
	rel, err := url.Parse(relStr)
	if err != nil {
		return relStr
	}
	return base.ResolveReference(rel).String()
}

// M3U8Playlist represents parsed HLS master playlist variants and subtitles.
type M3U8Playlist struct {
	IsMaster         bool                   `json:"isMaster"`
	HasSeparateAudio bool                   `json:"hasSeparateAudio,omitempty"`
	Variants         []M3U8Variant          `json:"variants"`
	Subtitles        []domain.SubtitleTrack `json:"subtitles"`
}

// M3U8Variant describes a single HLS quality tier.
type M3U8Variant struct {
	URL          string `json:"url"`
	Quality      int    `json:"quality"`
	QualityLabel string `json:"qualityLabel"`
	Bandwidth    int    `json:"bandwidth"`
}

// ParseM3U8 extracts variants and subtitle tracks from an HLS playlist.
func ParseM3U8(text, baseURL string) M3U8Playlist {
	out := M3U8Playlist{
		Variants:  []M3U8Variant{},
		Subtitles: []domain.SubtitleTrack{},
	}
	scanner := bufio.NewScanner(strings.NewReader(text))
	var pendingInf string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
			attrs := parseM3U8Attrs(strings.TrimPrefix(line, "#EXT-X-MEDIA:"))
			mediaType := strings.ToUpper(strings.TrimSpace(attrs["TYPE"]))
			if mediaType == "AUDIO" && strings.TrimSpace(attrs["URI"]) != "" {
				out.HasSeparateAudio = true
			} else if mediaType == "SUBTITLES" {
				if uri := attrs["URI"]; uri != "" {
					out.Subtitles = append(out.Subtitles, domain.SubtitleTrack{
						URL:   resolveURL(baseURL, uri),
						Lang:  attrs["LANGUAGE"],
						Label: attrs["NAME"],
					})
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			out.IsMaster = true
			pendingInf = strings.TrimPrefix(line, "#EXT-X-STREAM-INF:")
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if pendingInf != "" {
			attrs := parseM3U8Attrs(pendingInf)
			bw, _ := strconv.Atoi(attrs["BANDWIDTH"])
			q := 0
			label := "Auto"
			if m := resRegex.FindStringSubmatch(attrs["RESOLUTION"]); len(m) == 3 {
				if h, err := strconv.Atoi(m[2]); err == nil && h > 0 {
					q = h
					label = fmt.Sprintf("%dp", h)
				}
			}
			out.Variants = append(out.Variants, M3U8Variant{
				URL:          resolveURL(baseURL, line),
				Quality:      q,
				QualityLabel: label,
				Bandwidth:    bw,
			})
			pendingInf = ""
		}
	}
	return out
}

func parseM3U8Attrs(raw string) map[string]string {
	attrs := make(map[string]string)
	var key strings.Builder
	var val strings.Builder
	inKey := true
	inQuotes := false

	flush := func() {
		k := strings.TrimSpace(key.String())
		v := strings.Trim(strings.TrimSpace(val.String()), `"`)
		if k != "" {
			attrs[k] = v
		}
		key.Reset()
		val.Reset()
		inKey = true
	}

	for _, r := range raw {
		switch {
		case r == '"' && !inKey:
			inQuotes = !inQuotes
		case r == '=' && inKey:
			inKey = false
		case r == ',' && !inQuotes:
			flush()
		default:
			if inKey {
				key.WriteRune(r)
			} else {
				val.WriteRune(r)
			}
		}
	}
	flush()
	return attrs
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	clean := strings.TrimSpace(s)
	clean = strings.ReplaceAll(clean, "-", "+")
	clean = strings.ReplaceAll(clean, "_", "/")
	if rem := len(clean) % 4; rem != 0 {
		clean += strings.Repeat("=", 4-rem)
	}
	return base64.StdEncoding.DecodeString(clean)
}
