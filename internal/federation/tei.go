package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// WithTEI enables a local Hugging Face Text Embeddings Inference reranker.
// A share credential must never reach the encoder. The consumer opts in on
// the command line, never via a browser request or publisher response.
func (c Coordinator) WithTEI(endpoint string) (*Coordinator, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.User != nil || u.EscapedPath() != "/rerank" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("--tei requires a numeric loopback URL ending in /rerank")
	}
	c.tei = endpoint
	return &c, nil
}

// Scores are committed only when every batch returns a complete permutation.
// A slow or malformed response cannot leave mixed scales in the final list.
func (c *Coordinator) scoreTEI(ctx context.Context, query string, hits []Hit) bool {
	ctx, cancel := context.WithTimeout(ctx, min(3*time.Second, c.timeout))
	defer cancel()
	scores := make([]float64, len(hits))
	const batchSize = 16
	for start := 0; start < len(hits); start += batchSize {
		end := min(start+batchSize, len(hits))
		texts := make([]string, end-start)
		for i, h := range hits[start:end] {
			texts[i] = h.Title + "\n" + h.Snippet
		}
		if !c.teiBatch(ctx, query, texts, scores[start:end]) {
			return false
		}
	}
	for i, score := range scores {
		hits[i].Score = score
	}
	return true
}

func (c *Coordinator) teiBatch(ctx context.Context, query string, texts []string, scores []float64) bool {
	payload, err := json.Marshal(map[string]any{"query": query, "texts": texts, "raw_scores": false, "return_text": false, "truncate": true})
	if err != nil || len(payload) > 128<<10 {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tei, bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := shareHTTP.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	const maxReply = 32 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(raw) > maxReply {
		return false
	}
	var ranks []struct {
		Index *int     `json:"index"`
		Score *float64 `json:"score"`
		Text  *string  `json:"text"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&ranks) != nil || dec.Decode(new(any)) != io.EOF || len(ranks) != len(scores) {
		return false
	}
	seen := make([]bool, len(scores))
	for _, rank := range ranks {
		if rank.Index == nil || *rank.Index < 0 || *rank.Index >= len(scores) || seen[*rank.Index] ||
			rank.Score == nil || *rank.Score < 0 || *rank.Score > 1 || rank.Text != nil {
			return false
		}
		seen[*rank.Index] = true
		scores[*rank.Index] = *rank.Score
	}
	return true
}
