plugin.register({
  apiVersion: 1,
  id: "mock-provider",
  name: "Mock Provider",
  version: "1.0.0",
  lang: "en",
  categories: ["movie", "series"],
  capabilities: { home: true },

  getHome(page) {
    var base = globalThis.__MOCK_BASE_URL || "http://127.0.0.1:8080";
    var res = http.get(base + "/home?page=" + encodeURIComponent(page));
    var data = res.json();
    console.log("fetched home page " + page);
    return data;
  },

  search(query, page) {
    var base = globalThis.__MOCK_BASE_URL || "http://127.0.0.1:8080";
    if (query === "forbidden") {
      var bad = http.get(base + "/forbidden");
      if (bad.status === 403) {
        throw new PluginError("RATE_LIMITED", "blocked 403 by mock server");
      }
    }
    if (query === "malformed") {
      return http.get(base + "/malformed").json();
    }
    if (query === "invalid-shape") {
      return "not-an-object";
    }
    if (query === "infinite") {
      while (true) {}
    }
    if (query === "slow-http") {
      return http.get(base + "/slow").json();
    }
    if (query === "ssrf-redirect") {
      return http.get(base + "/redirect-private").json();
    }
    return http.get(base + "/search?q=" + url.encode(query) + "&page=" + url.encode(page)).json();
  },

  getDetails(mediaId) {
    var base = globalThis.__MOCK_BASE_URL || "http://127.0.0.1:8080";
    return http.get(base + "/details?id=" + url.encode(mediaId)).json();
  },

  getEpisodes(mediaId, page) {
    var base = globalThis.__MOCK_BASE_URL || "http://127.0.0.1:8080";
    return http.get(base + "/episodes?id=" + url.encode(mediaId) + "&page=" + url.encode(page)).json();
  },

  getStreams(mediaId, episodeKey) {
    var base = globalThis.__MOCK_BASE_URL || "http://127.0.0.1:8080";
    return http.get(base + "/streams?id=" + url.encode(mediaId) + "&ep=" + url.encode(episodeKey)).json();
  }
});
