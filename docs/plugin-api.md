# `mov-tui` Plugin & Extractor API (`apiVersion: 1`)

Dokumen ini mendefinisikan kontrak resmi untuk plugin provider dan JS extractor pada `mov-tui` (`apiVersion: 1`).

## Karakteristik Runtime

- **Engine:** Embedded JavaScript ES6+ (`dop251/goja`) tersandbox.
- **Eksekusi Sinkron:** Tidak ada *event loop* atau `async/await`. Seluruh fungsi bridge (`http.get`, `http.post`, dll.) berjalan **sinkron** dan mengembalikan hasil langsung.
- **Isolasi & Thread-Safety:** Setiap file `.js` dikompilasi sekali saat load, lalu setiap pemanggilan (`getHome`, `search`, `getDetails`, `getEpisodes`, `getStreams`) dijalankan pada instance VM baru yang bersih. **Jangan** mengandalkan variabel global mutable lintas pemanggilan.
- **Keamanan (Sandbox & SSRF):**
  - Tidak ada akses `require`, filesystem, environment variable, maupun eksekusi proses OS.
  - Seluruh request HTTP dilindungi SSRF guard pada level koneksi TCP (`Dialer.Control`) dengan `Proxy: nil`, memblokir loopback, link-local, multicast, IP privat RFC1918/ULA, dan CGNAT `100.64.0.0/10` secara default.
  - Untuk plugin server LAN pribadi atau pengujian lokal, aktifkan `allow_private` di konfigurasi plugin atau flag `--allow-private` pada `mov-tui plugin test`.

---

## Registrasi Plugin Provider

Setiap plugin wajib memanggil `plugin.register({...})` pada top-level script:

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

  // Opsional jika capabilities.home === false
  getHome(page) {
    return { items: [], nextPage: "" };
  },

  search(query, page) {
    return { items: [], nextPage: "" };
  },

  getDetails(mediaId) {
    return {
      id: mediaId,
      title: "Judul",
      mediaType: "movie",
      year: 2024,
      posterUrl: "https://...",
      synopsis: "Sinopsis singkat."
    };
  },

  // Wajib dan terpisah dari getDetails. Untuk film, kembalikan 1 episode dengan episodeKey: "main".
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
        seeders: 0, // opsional, khusus format "torrent"
        headers: { Referer: "https://example.com/" },
        subtitles: [
          { url: "https://cdn.example.com/en.vtt", lang: "en", label: "English" }
        ]
      }
    ];
  }
});
```

### Aturan Tipe & Field
- `apiVersion`: wajib `1`. Versi lain ditolak dengan error `UNSUPPORTED_API_VERSION`.
- `page`: string halaman (pemanggilan awal menerima `"1"`). Kembalikan `nextPage: ""` (atau hilangkan) jika sudah halaman terakhir.
- `mediaType`: salah satu dari `"movie"`, `"series"`, `"anime"`, `"other"`.
- `episodeKey`: pengenal unik episode **di dalam** sebuah `mediaId` (mis. `"main"`, `"s01e01"`). `getStreams(mediaId, episodeKey)` selalu menerima keduanya.
- `StreamSource.quality`: integer piksel vertikal (`1080`, `720`, `480`, `0` untuk auto/unknown). `qualityLabel` opsional untuk tampilan UI.
- `StreamSource.format`: `"mp4"`, `"hls"`, `"dash"`, atau `"embed"`.
  - Jika `"hls"`, Go core otomatis memecah master playlist `.m3u8` menjadi opsi kualitas bila tersedia.
  - Jika `"embed"`, Go core menjalankan `ExtractorRegistry` (Go + JS extractor). Kandidat `"embed"` yang gagal di-resolve dibuang sebelum sampai ke `mpv`.

---

## Error Baku (`PluginError`)

Plugin dapat melempar error terstruktur agar UI dan `plugin test` menampilkan alasan spesifik:

```js
throw new PluginError("RATE_LIMITED", "Terlalu banyak permintaan, coba lagi nanti");
```

Kode error yang didukung:
- `PARSE_FAILED`
- `RATE_LIMITED`
- `NOT_FOUND`
- `NETWORK_ERROR`
- `INVALID_RESPONSE` (juga dihasilkan otomatis oleh core bila tipe return JS tidak sesuai kontrak)

---

## Bridge API Tersedia di JS

- `http.get(url, opts?)` / `http.post(url, opts?)`
  - `opts`: `{ headers?: Record<string,string>, body?: string, bodyBase64?: string, timeoutMs?: number }`
  - Return: `{ status: number, headers: Record<string,string>, body: string, finalUrl: string, bodyBase64(): string, json(): any }`
- `html.parse(htmlString)`
  - Return `Document` (`goquery`): `select(css)` -> `Selection`, `selectFirst(css)` -> `Element`, `text()`, `html()`.
  - `Selection`: `length`, `get(idx)`, `first()`, `each(fn(el, idx))`, `map(fn(el, idx))`, `text()`, `attr(name)`.
  - `Element`: `select(css)`, `selectFirst(css)`, `text()`, `html()`, `attr(name)`.
- `crypto`:
  - `base64Encode(str)`, `base64Decode(str)`
  - `md5(str)`, `sha256(str)`, `hmacSha256(key, data)`
  - `aesCbcDecrypt(cipherBase64, keyStr, ivStr)`
- `url`:
  - `encode(str)`, `decode(str)`, `resolve(baseUrl, relativeUrl)`
- `m3u8.parse(playlistText, baseUrl)`:
  - Return `{ isMaster: boolean, variants: [{ url, quality, qualityLabel, bandwidth }], subtitles: [{ url, lang, label }] }`.
- `console.log(...)`, `console.warn(...)`, `console.error(...)`

---

## JS Extractor (`extractor.register`)

Repository juga dapat mendistribusikan script extractor mandiri:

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

## Skema `repo.json`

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
      "sha256": "<hex-sha256-wajib>"
    }
  ],
  "extractors": [
    {
      "apiVersion": 1,
      "id": "example-embed",
      "name": "Example Embed",
      "version": "1.0.0",
      "url": "https://example.com/extractors/example_embed.js",
      "sha256": "<hex-sha256-wajib>"
    }
  ]
}
```
