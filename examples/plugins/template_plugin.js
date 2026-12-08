// Template resmi plugin mov-tui (apiVersion: 1).
// Catatan: seluruh fungsi bridge (http.get/post, html.parse, dll.) berjalan SINKRON.

plugin.register({
  apiVersion: 1,
  id: "template-provider",
  name: "Template Provider",
  version: "1.0.0",
  lang: "en",
  categories: ["movie", "series"],
  capabilities: {
    home: true
  },

  getHome(page) {
    return {
      items: [
        {
          id: "sample-movie",
          title: "Sample Public Film",
          mediaType: "movie",
          year: 2024,
          posterUrl: ""
        }
      ],
      nextPage: ""
    };
  },

  search(query, page) {
    console.log("searching: " + query + " page=" + page);
    return { items: [], nextPage: "" };
  },

  getDetails(mediaId) {
    return {
      id: mediaId,
      title: "Sample Public Film",
      mediaType: "movie",
      year: 2024,
      synopsis: "Contoh metadata plugin."
    };
  },

  // Wajib terpisah dari getDetails. Untuk film, kembalikan 1 episode dengan episodeKey: "main".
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
        url: "https://example.com/video.mp4",
        quality: 1080,
        qualityLabel: "1080p",
        server: "Main",
        format: "mp4",
        headers: { Referer: "https://example.com/" },
        subtitles: []
      }
    ];
  }
});
