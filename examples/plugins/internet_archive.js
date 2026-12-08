// Reference provider powered by the official public Internet Archive API (public domain).
// Note: archive.org serves direct media files (.mp4 / .ogv) via /download/<id>/<file>.

plugin.register({
  apiVersion: 1,
  id: "internet-archive",
  name: "Internet Archive",
  version: "1.0.0",
  lang: "en",
  categories: ["movie"],
  capabilities: {
    home: true
  },

  getHome(page) {
    return this._query('mediatype:movies AND collection:feature_films AND (subject:"Comedy" OR subject:"Adventure" OR subject:"Drama")', page, "downloads desc");
  },

  search(query, page) {
    return this._query("(" + query + ") AND mediatype:movies", page, "");
  },

  _query(solrQuery, page, sortBy) {
    var p = parseInt(page || "1", 10);
    if (isNaN(p) || p < 1) p = 1;
    var apiUrl = "https://archive.org/advancedsearch.php?q=" +
      url.encode(solrQuery) +
      "&fl[]=identifier&fl[]=title&fl[]=year&rows=20&page=" + p + "&output=json";
    if (sortBy) {
      apiUrl += "&sort[]=" + url.encode(sortBy);
    }

    var res = http.get(apiUrl);
    if (res.status !== 200) {
      throw new PluginError("NETWORK_ERROR", "archive.org HTTP " + res.status);
    }
    var data = res.json();
    var docs = (data && data.response && data.response.docs) ? data.response.docs : [];
    var items = [];
    for (var i = 0; i < docs.length; i++) {
      var d = docs[i];
      if (!d.identifier || !d.title) continue;
      items.push({
        id: String(d.identifier),
        title: String(d.title),
        mediaType: "movie",
        year: parseInt(d.year || "0", 10) || 0,
        posterUrl: "https://archive.org/services/img/" + url.encode(String(d.identifier))
      });
    }
    var nextPage = docs.length >= 20 ? String(p + 1) : "";
    return { items: items, nextPage: nextPage };
  },

  getDetails(mediaId) {
    var res = http.get("https://archive.org/metadata/" + url.encode(mediaId));
    if (res.status !== 200) {
      throw new PluginError("NOT_FOUND", "metadata HTTP " + res.status);
    }
    var meta = res.json().metadata || {};
    var desc = meta.description || "";
    if (Array.isArray(desc)) desc = desc.join("\n");
    var cleanDesc = String(desc);
    if (cleanDesc.indexOf("<") !== -1) {
      cleanDesc = html.parse("<div>" + cleanDesc + "</div>").text();
    }
    cleanDesc = cleanDesc.replace(/\s+/g, " ").trim();
    if (cleanDesc.length > 500) {
      cleanDesc = cleanDesc.slice(0, 497) + "...";
    }
    return {
      id: mediaId,
      title: String(meta.title || mediaId),
      mediaType: "movie",
      year: parseInt(meta.year || "0", 10) || 0,
      posterUrl: "https://archive.org/services/img/" + encodeURIComponent(mediaId),
      synopsis: cleanDesc
    };
  },

  getEpisodes(mediaId, page) {
    return {
      items: [{ episodeKey: "main", title: "Full Movie", seasonNum: 1, episodeNum: 1 }],
      nextPage: ""
    };
  },

  getStreams(mediaId, episodeKey) {
    var res = http.get("https://archive.org/metadata/" + url.encode(mediaId));
    if (res.status !== 200) {
      throw new PluginError("NETWORK_ERROR", "metadata HTTP " + res.status);
    }
    var files = res.json().files || [];
    var streams = [];
    for (var i = 0; i < files.length; i++) {
      var f = files[i];
      var name = String(f.name || "");
      var lower = name.toLowerCase();
      if (lower.endsWith(".mp4") || lower.endsWith(".ogv")) {
        var height = parseInt(f.height || "0", 10) || 0;
        var encodedPath = name.split("/").map(function(seg) {
          return encodeURIComponent(seg);
        }).join("/");
        streams.push({
          url: "https://archive.org/download/" + encodeURIComponent(mediaId) + "/" + encodedPath,
          quality: height,
          qualityLabel: height > 0 ? height + "p" : "Direct",
          server: "Archive.org (" + (f.format || "MP4") + ")",
          format: "mp4"
        });
      }
    }
    if (streams.length === 0) {
      throw new PluginError("NOT_FOUND", "no .mp4 or .ogv streams found");
    }
    return streams;
  }
});
