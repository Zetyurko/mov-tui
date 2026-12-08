# `mov-tui` Plugin & Extractor API (`apiVersion: 1`)

This document defines the official contract for provider plugins and JS extractors in `mov-tui` (`apiVersion: 1`).

## Runtime Characteristics

- **Engine:** Sandboxed embedded JavaScript ES6+ (`dop251/goja`).
- **Synchronous Execution:** There is no *event loop* or `async/await`. All bridge functions (`http.get`, `http.post`, etc.) execute **synchronously** and return results directly.
- **Isolation & Thread-Safety:** Each `.js` file is compiled once on load, and every invocation (`getHome`, `search`, `getDetails`, `getEpisodes`, `getStreams`) runs in a fresh, clean VM instance. **Do not** rely on mutable global state across calls.
- **Security (Sandbox & SSRF):**
  - No access to `require`, filesystem, environment variables, or OS process execution.
  - All HTTP requests are protected by a TCP-level SSRF guard (`Dialer.Control`) with `Proxy: nil`, blocking loopback, link-local, multicast, RFC1918/ULA private IPs, and CGNAT `100.64.0.0/10` by default.
  - For private LAN servers or local testing, enable `allow_private` in the plugin config or pass `--allow-private` to `mov-tui plugin test`.

---

## Provider Plugin Registration

Every plugin must call `plugin.register({...})` at the top level of the script:

```js
plugin.register({
  apiVersion: 1,
  id: "my-provider",
  name: "My Provider",
  version: "1.0.0",
  lang: "en",
  categories: ["movie", "series"],
  capabilities: {
    home: true
  },

  // Optional if capabilities.home === false
  getHome(page) {
    return { items: [], nextPage: "" };
  },

  search(query, page) {
    return { items: [], nextPage: "" };
  },

  getDetails(mediaId) {
    return {
      id: mediaId,
      title: "Title",
      mediaType: "movie",
      year: 2024,
      posterUrl: "https://...",
      synopsis: "Short synopsis."
    };
  },

  // Required and separate from getDetails. For movies, return 1 episode with episodeKey: "main".
  getEpisodes(mediaId, page) {
    return {
      items: [
        {
          episodeKey: "main",
          title: "Full Movie",
          seasonNum: 1,
          episodeNum: 1
        }
      ],
      nextPage: ""
    };
  },

  getStreams(mediaId, episodeKey) {
    return [
      {
        url: "https://cdn.example.com/video.mp4",
        quality: 1080,
        qualityLabel: "1080p",
        server: "Main CDN",
        format: "mp4",
        seeders: 0, // optional, for format "torrent"
        headers: { Referer: "https://example.com/" },
        subtitles: [
          { url: "https://cdn.example.com/en.vtt", lang: "en", label: "English" }
        ]
      }
    ];
  }
});
```

### Type & Field Rules
- `apiVersion`: must be `1`. Any other version is rejected with `UNSUPPORTED_API_VERSION`.
- `page`: page string (initial calls receive `"1"`). Return `nextPage: ""` (or omit it) on the last page.
- `mediaType`: one of `"movie"`, `"series"`, `"anime"`, `"other"`.
- `episodeKey`: unique episode identifier **within** a `mediaId` (e.g., `"main"`, `"s01e01"`). `getStreams(mediaId, episodeKey)` always receives both.
- `StreamSource.quality`: vertical pixel integer (`1080`, `720`, `480`, `0` for auto/unknown). `qualityLabel` is optional for UI display.
- `StreamSource.format`: `"mp4"`, `"hls"`, `"dash"`, `"torrent"`, or `"embed"`.
  - If `"hls"`, the Go core automatically expands master `.m3u8` playlists into quality variants when available.
  - If `"embed"`, the Go core runs `ExtractorRegistry` (Go + JS extractors). Failed `"embed"` candidates are dropped before reaching `mpv`.

---

## Standard Errors (`PluginError`)

Plugins can throw structured errors so the UI and `plugin test` display specific failure reasons:

```js
throw new PluginError("RATE_LIMITED", "Too many requests, please try again later");
```

Supported error codes:
- `PARSE_FAILED`
- `RATE_LIMITED`
- `NOT_FOUND`
- `NETWORK_ERROR`
- `INVALID_RESPONSE` (also generated automatically by the core if a JS return type violates the contract)

---

## Available JS Bridge APIs

- `http.get(url, opts?)` / `http.post(url, opts?)`
  - `opts`: `{ headers?: Record<string,string>, body?: string, bodyBase64?: string, timeoutMs?: number }`
  - Returns: `{ status: number, headers: Record<string,string>, body: string, finalUrl: string, bodyBase64(): string, json(): any }`
- `html.parse(htmlString)`
  - Returns `Document` (`goquery`): `select(css)` -> `Selection`, `selectFirst(css)` -> `Element`, `text()`, `html()`.
  - `Selection`: `length`, `get(idx)`, `first()`, `each(fn(el, idx))`, `map(fn(el, idx))`, `text()`, `attr(name)`.
  - `Element`: `select(css)`, `selectFirst(css)`, `text()`, `html()`, `attr(name)`.
- `crypto`:
  - `base64Encode(str)`, `base64Decode(str)`
  - `md5(str)`, `sha256(str)`, `hmacSha256(key, data)`
  - `aesCbcDecrypt(cipherBase64, keyStr, ivStr)`
- `url`:
  - `encode(str)`, `decode(str)`, `resolve(baseUrl, relativeUrl)`
- `m3u8.parse(playlistText, baseUrl)`:
  - Returns `{ isMaster: boolean, variants: [{ url, quality, qualityLabel, bandwidth }], subtitles: [{ url, lang, label }] }`.
- `console.log(...)`, `console.warn(...)`, `console.error(...)`

---

## JS Extractor (`extractor.register`)

Repositories may also distribute standalone extractor scripts:

```js
extractor.register({
  apiVersion: 1,
  id: "example-embed",
  name: "Example Embed",
  match(url) {
    return url.indexOf("embed.example.com/") !== -1;
  },
  extract(source) {
    // source = { url, headers, server, quality, qualityLabel }
    return [
      {
        url: "https://cdn.example.com/resolved.m3u8",
        quality: 0,
        qualityLabel: "Auto",
        server: source.server || "Example Embed",
        format: "hls",
        headers: { Referer: source.url }
      }
    ];
  }
});
```

---

## `repo.json` Schema

```json
{
  "name": "Example Repository",
  "description": "Public domain and community plugins",
  "manifestVersion": 1,
  "plugins": [
    {
      "apiVersion": 1,
      "id": "internet-archive",
      "name": "Internet Archive",
      "version": "1.0.0",
      "lang": "en",
      "categories": ["movie"],
      "description": "Public domain films from archive.org",
      "url": "https://example.com/plugins/internet_archive.js",
      "sha256": "<required-hex-sha256>"
    }
  ],
  "extractors": [
    {
      "apiVersion": 1,
      "id": "example-embed",
      "name": "Example Embed",
      "version": "1.0.0",
      "url": "https://example.com/extractors/example_embed.js",
      "sha256": "<required-hex-sha256>"
    }
  ]
}
```
