package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/dirstral/dirstral-cli/internal/protocol"
)

// Span carries only the coordinates and derivation approved for release.
// Pointers distinguish a missing start time from a recording's first frame.
type Span struct {
	Kind       string `json:"kind"`
	Derivation string `json:"derivation,omitempty"`
	StartLine  int    `json:"start_line,omitempty"`
	EndLine    int    `json:"end_line,omitempty"`
	Page       int    `json:"page,omitempty"`
	StartMS    *int64 `json:"start_ms,omitempty"`
	EndMS      *int64 `json:"end_ms,omitempty"`
}

func (s Span) valid() bool {
	if s.Derivation != "" && s.Derivation != "generated" && s.Derivation != "observed" {
		return false
	}
	noLines := s.StartLine == 0 && s.EndLine == 0
	noTimes := s.StartMS == nil && s.EndMS == nil
	switch s.Kind {
	case "lines":
		return noTimes && s.Page == 0 && s.StartLine > 0 && s.EndLine >= s.StartLine
	case "page":
		return noTimes && noLines && s.Page > 0
	case "time":
		return noLines && s.Page == 0 && s.StartMS != nil && s.EndMS != nil && *s.StartMS >= 0 && *s.EndMS > *s.StartMS
	case "document":
		return noTimes && noLines && s.Page == 0
	}
	return false
}

type shareReply struct {
	Publisher        string `json:"publisher"`
	Share            string `json:"share"`
	Revision         string `json:"revision"`
	IndexingComplete *bool  `json:"indexing_complete"`
	Hits             []struct {
		Evidence
		Snippet string   `json:"snippet"`
		Score   *float64 `json:"score"`
	} `json:"hits"`
}

func (p peer) search(ctx context.Context, q Query) ([]Hit, string) {
	token := strings.TrimSpace(os.Getenv(p.TokenEnv))
	if token == "" {
		return nil, "missing_token"
	}
	init := map[string]any{
		"protocolVersion": protocol.DefaultProtocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "dirstral", "version": "1"},
	}
	var initialized struct {
		Version string `json:"protocolVersion"`
	}
	if status := p.rpc(ctx, token, 1, protocol.RPCMethodInitialize, init, &initialized); status != "" {
		return nil, status
	}
	if initialized.Version != protocol.DefaultProtocolVersion {
		return nil, "invalid"
	}
	if status := p.rpc(ctx, token, 0, protocol.RPCMethodNotificationsInitialized, map[string]any{}, nil); status != "" {
		return nil, status
	}
	params := map[string]any{"name": "dirstral_search_share", "arguments": map[string]any{"query": q.Query, "k": q.K}}
	var call struct {
		IsError bool            `json:"isError"`
		Reply   json.RawMessage `json:"structuredContent"`
	}
	if status := p.rpc(ctx, token, 2, protocol.RPCMethodToolsCall, params, &call); status != "" {
		return nil, status
	}
	if call.IsError {
		return nil, "error"
	}
	var reply shareReply
	dec := json.NewDecoder(bytes.NewReader(call.Reply))
	dec.DisallowUnknownFields()
	if dec.Decode(&reply) != nil {
		return nil, "invalid"
	}
	if reply.Publisher != p.Publisher || reply.Share != p.Share || !peerID.MatchString(reply.Revision) ||
		reply.IndexingComplete == nil || reply.Hits == nil || len(reply.Hits) > q.K {
		return nil, "invalid"
	}
	hits := make([]Hit, 0, len(reply.Hits))
	for _, match := range reply.Hits {
		for _, value := range []string{match.Title, match.Owner, match.License} {
			if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 512 {
				return nil, "invalid"
			}
		}
		if !peerID.MatchString(match.AssetID) || match.Score == nil || !match.Span.valid() || strings.TrimSpace(match.RepType) == "" ||
			strings.TrimSpace(match.Snippet) == "" || utf8.RuneCountInString(match.Snippet) > 480 {
			return nil, "invalid"
		}
		source := Source{Peer: p.ID, Publisher: p.Publisher, Share: p.Share, Revision: reply.Revision, Evidence: match.Evidence}
		hits = append(hits, Hit{Title: match.Title, Snippet: match.Snippet, Sources: []Source{source}})
	}
	if !*reply.IndexingComplete {
		return hits, "indexing"
	}
	return hits, "ok"
}

// Share endpoints are stateless. Never fall back to the operator's MCP token,
// follow redirects, or retry a metered call. Peer bodies stay out of errors.
var shareHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (p peer) rpc(ctx context.Context, token string, id int, method string, params map[string]any, result any) string {
	msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if result != nil {
		msg["id"] = id
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return "invalid"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(data))
	if err != nil {
		return "invalid"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(protocol.MCPProtocolVersionHeader, protocol.DefaultProtocolVersion)
	resp, err := shareHTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timeout"
		}
		return "offline"
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "revoked"
	case http.StatusTooManyRequests:
		return "limited"
	case http.StatusOK, http.StatusAccepted:
	default:
		return "error"
	}
	if result == nil {
		if resp.StatusCode != http.StatusAccepted {
			return "invalid"
		}
		return ""
	}
	const maxReply = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *struct{}       `json:"error"`
	}
	if err != nil || len(raw) > maxReply || !utf8.Valid(raw) || json.Unmarshal(raw, &envelope) != nil ||
		envelope.JSONRPC != "2.0" || envelope.ID != id {
		return "invalid"
	}
	if envelope.Error != nil {
		return "error"
	}
	if json.Unmarshal(envelope.Result, result) != nil {
		return "invalid"
	}
	return ""
}
