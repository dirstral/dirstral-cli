package test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elsefind/elsefind-cli/internal/federation"
)

func TestFederationLocalCrossEncoder(t *testing.T) {
	first := archivePeer(t, 0, func() map[string]any { return shareResults(0, "ветер") })
	second := archivePeer(t, 1, func() map[string]any { return shareResults(1, "wind") })
	c := searcher(t, 5*time.Second, first, second)
	for _, url := range []string{"https://remote.example/rerank", "http://localhost/rerank", "http://user:pass@127.0.0.1/rerank", "http://127.0.0.1/other", "http://127.0.0.1/rerank?x=y"} {
		if _, err := c.WithTEI(url); err == nil {
			t.Errorf("accepted %q", url)
		}
	}
	q := federation.Query{Query: "ветер", K: 2}
	base, err := c.Search(context.Background(), q)
	if err != nil || base.Ranking != "bm25" || len(base.Hits) != 2 || base.Hits[0].Snippet != "ветер" {
		t.Fatalf("baseline: %+v %v", base, err)
	}
	for _, tc := range []struct{ name, reply string }{
		{"valid", `[{"index":1,"score":0.97},{"index":0,"score":0.12}]`},
		{"missing", `[{"index":1,"score":0.97}]`},
		{"duplicate", `[{"index":1,"score":0.97},{"index":1,"score":0.12}]`},
		{"invalid", `[{"index":2,"score":0.97},{"index":0,"score":0.12}]`},
		{"missing_score", `[{"index":1},{"index":0,"score":0.12}]`},
		{"extra", `[{"index":1,"score":0.97},{"index":0,"score":0.12}] {}`},
		{"oversize", strings.Repeat(" ", 33<<10) + `[{"index":1,"score":0.97},{"index":0,"score":0.12}]`},
		{"unavailable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rerank" || r.Header.Get("Authorization") != "" || r.Method != "POST" {
					t.Error("unexpected reranker request")
				}
				var in struct {
					Query      string   `json:"query"`
					Texts      []string `json:"texts"`
					RawScores  bool     `json:"raw_scores"`
					ReturnText bool     `json:"return_text"`
					Truncate   bool     `json:"truncate"`
				}
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if decoder.Decode(&in) != nil || in.Query != q.Query || len(in.Texts) != 2 || in.Texts[0] != "Bulletin\nветер" || in.Texts[1] != "Bulletin\nwind" || in.RawScores || in.ReturnText || !in.Truncate {
					t.Error("unexpected fields sent to local cross-encoder")
				}
				if tc.reply == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer server.Close()
			scorer, err := c.WithTEI(server.URL + "/rerank")
			if err != nil {
				t.Fatal(err)
			}
			result, err := scorer.Search(context.Background(), q)
			if err != nil || result.Partial || len(result.Hits) != 2 {
				t.Fatalf("%+v %v", result, err)
			}
			if tc.name == "valid" {
				if result.Ranking != "tei" || result.Hits[0].Score != 0.97 || result.Hits[0].Sources[0].Peer != "p1" {
					t.Fatalf("bad rerank: %+v", result)
				}
			} else if result.Ranking != "bm25_fallback" || result.Hits[0].Snippet != "ветер" || result.Hits[0].Score != base.Hits[0].Score || result.Hits[1].Score != base.Hits[1].Score {
				t.Fatalf("incomplete fallback: %+v", result)
			}
		})
	}
}
