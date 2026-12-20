package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elsefind/elsefind-cli/internal/app"
	"github.com/elsefind/elsefind-cli/internal/federation"
	"github.com/elsefind/elsefind-cli/internal/protocol"
)

func peerFile(t *testing.T, urls ...string) string {
	t.Helper()
	var peers []map[string]string
	for i, url := range urls {
		env := fmt.Sprintf("ARCHIVE_%d", i)
		t.Setenv(env, "test-credential-"+env)
		id := fmt.Sprintf("p%d", i)
		peers = append(peers, map[string]string{"id": id, "publisher": id, "share": "public", "token_env": env, "endpoint": url + "/shares/public/mcp"})
	}
	data, err := json.Marshal(map[string]any{"peers": peers})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "peers.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func searcher(t *testing.T, timeout time.Duration, urls ...string) *federation.Coordinator {
	t.Helper()
	c, err := federation.Load(peerFile(t, urls...), timeout)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Each server requires its own credential on every call, returns no session,
// and shares a local asset ID with other servers.
func archivePeer(t *testing.T, i int, answer func() map[string]any) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/shares/public/mcp" ||
			r.Header.Get("Authorization") != fmt.Sprintf("Bearer test-credential-ARCHIVE_%d", i) ||
			r.Header.Get(protocol.MCPProtocolVersionHeader) != protocol.DefaultProtocolVersion {
			t.Errorf("peer %d: unexpected request target, protocol or token", i)
			w.WriteHeader(403)
			return
		}
		var req struct {
			ID     int
			Method string
			Params struct {
				Name      string
				Arguments struct {
					Query string
					K     int
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var result map[string]any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": protocol.DefaultProtocolVersion}
		case "notifications/initialized":
			if req.ID != 0 {
				t.Error("unexpected notification ID")
			}
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/call":
			if req.Params.Name != "dirstral_search_share" || req.Params.Arguments.Query != "ветер" || req.Params.Arguments.K != 2 {
				t.Error("invalid tool call")
			}
			result = map[string]any{"structuredContent": answer()}
		default:
			t.Errorf("unexpected method %s", req.Method)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func shareResults(i int, text string) map[string]any {
	hit := map[string]any{"asset_id": "local1", "title": "Bulletin", "owner": fmt.Sprintf("Owner %d", i), "license": "review",
		"rep_type": "transcript", "snippet": text, "score": 10000 - i*5000, "span": map[string]any{"kind": "time", "start_ms": 0, "end_ms": 3500, "derivation": "observed"}}
	return map[string]any{"publisher": fmt.Sprintf("p%d", i), "share": "public", "revision": "r2", "indexing_complete": true, "hits": []map[string]any{hit}}
}

func TestFederationReranksAcrossPeersAndRetainsDuplicateProvenance(t *testing.T) {
	var started atomic.Int32
	gate := make(chan struct{})
	var urls []string
	for i, text := range []string{"distractor", "Сильный ВЕТЕР", "Сильный  ВЕТЕР"} {
		urls = append(urls, archivePeer(t, i, func() map[string]any {
			if started.Add(1) == 3 {
				close(gate)
			}
			select {
			case <-gate:
			case <-time.After(2 * time.Second):
				t.Error("not concurrent")
			}
			return shareResults(i, text)
		}))
	}
	c := searcher(t, 3*time.Second, urls...)
	q := federation.Query{Query: " ветер ", K: 2}
	res, err := c.Search(context.Background(), q)
	if err != nil || res.Partial || len(res.Peers) != 3 || len(res.Hits) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Hits[0].Snippet != "Сильный ВЕТЕР" || len(res.Hits[0].Sources) != 2 || res.Hits[0].Score <= res.Hits[1].Score {
		t.Fatalf("ranking: %+v", res)
	}
	for i, s := range res.Hits[0].Sources {
		if s.Peer != fmt.Sprintf("p%d", i+1) || s.Publisher != s.Peer || s.Revision != "r2" || s.Owner != fmt.Sprintf("Owner %d", i+1) || s.AssetID != "local1" ||
			s.Span.Derivation != "observed" || s.Span.StartMS == nil || *s.Span.StartMS != 0 {
			t.Fatalf("bad source: %+v", s)
		}
	}
	q.Across = []string{"p2"}
	res, err = c.Search(context.Background(), q)
	if err != nil || len(res.Peers) != 1 || res.Peers[0].ID != "p2" || started.Load() != 4 {
		t.Fatalf("selection: %+v %v", res, err)
	}
	for _, selection := range [][]string{{}, {"p2", "p2"}, {"p0", "untrusted"}} {
		q.Across = selection
		if _, err = c.Search(context.Background(), q); err == nil || started.Load() != 4 {
			t.Fatal("invalid selection sent to peers")
		}
	}
}

func TestFederationPartialAndUntrustedPeers(t *testing.T) {
	var urls []string
	add := func(h http.HandlerFunc) *httptest.Server {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		urls = append(urls, s.URL)
		return s
	}
	for _, code := range []int{401, 403, 429, 503} {
		add(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private error", code) })
	}
	add(func(w http.ResponseWriter, r *http.Request) {
		// Wait for the client's deadline. Use a hard cap so a regression
		// cannot hang the whole suite.
		_ = json.NewDecoder(r.Body).Decode(new(any))
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
			t.Error("client did not cancel timed out request")
		}
	})
	offline := add(func(w http.ResponseWriter, r *http.Request) { t.Error("contacted offline peer") })
	add(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", 1<<20+1))) })
	add(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("redirect followed")
		}
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	})
	urls = append(urls,
		archivePeer(t, 8, func() map[string]any { return shareResults(0, "spoofed") }),
		archivePeer(t, 9, func() map[string]any {
			result := shareResults(9, "bad span")
			result["hits"].([]map[string]any)[0]["span"] = map[string]any{"kind": "time", "end_ms": 10}
			return result
		}),
		archivePeer(t, 10, func() map[string]any {
			result := shareResults(10, "indexed portion")
			result["indexing_complete"] = false
			return result
		}),
		archivePeer(t, 11, func() map[string]any {
			result := shareResults(11, "")
			result["hits"] = []any{}
			return result
		}),
		archivePeer(t, 12, func() map[string]any { t.Error("missing credential sent"); return nil }),
		archivePeer(t, 13, func() map[string]any {
			result := shareResults(13, "private metadata")
			result["hits"].([]map[string]any)[0]["rel_path"] = "unreleased"
			return result
		}),
		archivePeer(t, 14, func() map[string]any { return shareResults(14, strings.Repeat("ø", 481)) }),
	)
	offline.Close()
	c := searcher(t, time.Second, urls...)
	t.Setenv("ARCHIVE_12", "")
	t.Setenv("DIR2MCP_AUTH_TOKEN", "operator-credential")
	result, err := c.Search(context.Background(), federation.Query{Query: "ветер", K: 2})
	if err != nil || !result.Partial || len(result.Hits) != 1 || result.Hits[0].Snippet != "indexed portion" {
		t.Fatalf("partial: %+v %v", result, err)
	}
	for i, status := range []string{"revoked", "revoked", "limited", "error", "timeout", "offline", "invalid", "error", "invalid", "invalid", "indexing", "ok", "missing_token", "invalid", "invalid"} {
		if got := result.Peers[i].Status; got != status {
			t.Errorf("peer %d: got %s want %s", i, got, status)
		}
	}
}

func TestFederationLocalAPI(t *testing.T) {
	const addr = "127.0.0.1:8090"
	url := archivePeer(t, 0, func() map[string]any { return shareResults(0, "ветер") })
	c := searcher(t, time.Second, url)
	handler := app.FederationHandler(c, addr)
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest("GET", "http://"+addr+"/", nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), "<title>Elsefind | Archive search</title>") {
		t.Fatal("expected the Elsefind search UI")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://"+addr+"/api/peers", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "p0") || strings.Contains(w.Body.String(), "ARCHIVE") || strings.Contains(w.Body.String(), url) {
		t.Fatal("peer metadata was not sanitized")
	}
	const body = `{"query":"ветер","k":2,"across":["p0"]}`
	for _, tt := range []struct {
		host, origin, typ, body string
		status                  int
	}{
		{addr, "http://" + addr, "application/json", body, 200},
		{addr, "https://other.invalid", "application/json", body, 403},
		{"other.invalid", "", "application/json", body, 403},
		{addr, "", "text/plain", body, 415},
		{addr, "", "application/json", body + "{}", 400},
		{addr, "", "application/json", `{"query":"x","across":["p0"],"endpoint":"https://other.invalid"}`, 400},
		{addr, "", "application/json", `{"query":"x","across":[]}`, 400},
		{addr, "", "application/json", `{"query":"x"}`, 400},
		{addr, "", "application/json", `{"query":"x","across":null}`, 400},
		{addr, "", "application/json", `{"query":"x","k":21,"across":["p0"]}`, 400},
		{addr, "", "application/json", `{"query":"` + strings.Repeat("x", 513) + `","across":["p0"]}`, 400},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+tt.host+"/api/search", strings.NewReader(tt.body))
		r.Header.Set("Content-Type", tt.typ)
		r.Header.Set("Origin", tt.origin)
		handler.ServeHTTP(w, r)
		if w.Code != tt.status || w.Header().Get("Cache-Control") != "no-store" || (w.Code == 200 && !strings.Contains(w.Body.String(), "ветер")) {
			t.Errorf("status %d want %d: %s", w.Code, tt.status, w.Body)
		}
	}
	for _, bad := range []string{"http://public.invalid", "https://user:pass@example.com", "https://example.com?token=redacted", "file:///etc/hosts"} {
		if _, err := federation.Load(peerFile(t, bad), time.Second); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestFederationCredentialsArePerPeer(t *testing.T) {
	path := peerFile(t, "https://a.example", "https://b.example")
	t.Setenv("ARCHIVE_1", os.Getenv("ARCHIVE_0"))
	if _, err := federation.Load(path, time.Second); err == nil {
		t.Error("reused peer credential accepted")
	}
	t.Setenv("ARCHIVE_1", "")
	for _, admin := range []string{os.Getenv("ARCHIVE_0"), " \t" + os.Getenv("ARCHIVE_0") + "\n"} {
		t.Setenv("DIR2MCP_AUTH_TOKEN", admin)
		if _, err := federation.Load(path, time.Second); err == nil {
			t.Error("administrator credential accepted")
		}
	}
}

type failingReportWriter struct {
	remaining int
}

func (w *failingReportWriter) Write(p []byte) (int, error) {
	w.remaining--
	if w.remaining < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestFederationReportStopsOnWriteFailure(t *testing.T) {
	result := federation.Result{
		Peers:   []federation.PeerStatus{{ID: "p0"}},
		Partial: true,
		Hits:    []federation.Hit{{Title: "Bulletin", Sources: []federation.Source{{Peer: "p0"}}}},
	}
	// Fail at the ranking, peer, coverage, hit and citation lines in turn.
	for line := 0; line < 5; line++ {
		w := &failingReportWriter{remaining: line}
		if err := app.WriteFederationReport(w, result); !errors.Is(err, io.ErrClosedPipe) || w.remaining != -1 {
			t.Fatalf("report failed to stop at line %d: remaining=%d err=%v", line+1, w.remaining, err)
		}
	}
}
