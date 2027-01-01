package request

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
)

// The synthetic library contains one distinct native work for every two
// format records. Exercise the complete projection, including the cached
// API read shape, rather than the grouping helper in isolation.
func BenchmarkBookLiveProjection(b *testing.B) {
	for _, works := range []int{500, 2000, 8000} {
		b.Run(fmt.Sprintf("works_%d", works), func(b *testing.B) {
			books := make([]map[string]any, 0, 2*works)
			for i := 0; i < works; i++ {
				for j, format := range []string{"ebook", "audiobook"} {
					books = append(books, map[string]any{"id": 2*i + j + 1, "authorId": 1, "foreignBookId": fmt.Sprintf("pd:%d", i), "title": "Public domain fixture", "mediaType": format, "monitored": true, "statistics": map[string]int{"bookFileCount": 1 - j}})
				}
			}
			payload, _ := json.Marshal(books)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/book":
					_, _ = w.Write(payload)
				case "/api/v1/queue":
					_, _ = w.Write([]byte(`{"records":[],"totalRecords":0}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			client := chaptarr.NewClient(upstream.URL, "fixture")
			b.ReportAllocs()
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				projection, err := buildBookLiveProjection(client)
				if err != nil || len(projection.Formats) != works || projection.Formats["pd:0"][BookFormatEbook] != StatusAvailable || projection.Formats["pd:0"][BookFormatAudiobook] != StatusRequested || projection.NarrationSources["pd:0"] != 2 {
					b.Fatalf("projection mismatch: %v", err)
				}
			}
		})
	}
}
