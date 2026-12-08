extractor.register({
  apiVersion: 1,
  id: "mock-embed-extractor",
  name: "Mock Embed Extractor",
  version: "1.0.0",

  match(targetUrl) {
    return targetUrl.indexOf("/embed/") !== -1;
  },

  extract(source) {
    var res = http.get(source.url, { headers: source.headers || {} });
    if (res.status !== 200) {
      throw new PluginError("NOT_FOUND", "embed returned " + res.status);
    }
    var doc = html.parse(res.body);
    var streamUrl = doc.selectFirst("#resolved-stream").attr("data-src");
    if (!streamUrl) {
      throw new PluginError("PARSE_FAILED", "missing #resolved-stream");
    }
    return [
      {
        url: url.resolve(source.url, streamUrl),
        quality: 0,
        qualityLabel: "Auto",
        server: source.server || "MockEmbed",
        format: "hls",
        headers: { Referer: source.url }
      }
    ];
  }
});
