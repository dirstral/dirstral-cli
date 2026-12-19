// Package federation searches independently operated shares over stateless MCP.
package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Identity is the only part of peer configuration exposed to web clients.
type Identity struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Publisher string `json:"publisher"`
	Share     string `json:"share"`
}

type peer struct {
	Identity
	Endpoint string `json:"endpoint"`
	TokenEnv string `json:"token_env"`
}

type Coordinator struct {
	peers   []peer
	timeout time.Duration
	tei     string
}

type Query struct {
	Query  string   `json:"query"`
	K      int      `json:"k"`
	Across []string `json:"across,omitempty"`
}

type PeerStatus struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Count     int    `json:"count"`
}

type Result struct {
	Ranking string       `json:"ranking"`
	Partial bool         `json:"partial"`
	Peers   []PeerStatus `json:"peers"`
	Hits    []Hit        `json:"hits"`
}

type Hit struct {
	Title   string   `json:"title"`
	Snippet string   `json:"snippet"`
	Score   float64  `json:"score"`
	Sources []Source `json:"sources"`
}

type Source struct {
	Peer      string `json:"peer"`
	Publisher string `json:"publisher"`
	Share     string `json:"share"`
	Revision  string `json:"revision"`
	Evidence
}

type Evidence struct {
	AssetID string `json:"asset_id"`
	Title   string `json:"title"`
	Owner   string `json:"owner"`
	License string `json:"license"`
	RepType string `json:"rep_type"`
	Span    Span   `json:"span"`
}

var (
	peerID  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	envName = regexp.MustCompile(`^[A-Z_][A-Z_0-9]{0,127}$`)
)

// Load accepts only operator-configured targets. Callers may select IDs, never
// supply a URL or choose which environment variable a peer receives.
func Load(path string, timeout time.Duration) (*Coordinator, error) {
	if timeout <= 0 || timeout > time.Minute {
		return nil, errors.New("timeout must be positive and at most one minute")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	const maxConfig = 256 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxConfig+1))
	var config struct {
		Peers []peer `json:"peers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err != nil || len(data) > maxConfig || !utf8.Valid(data) || decoder.Decode(&config) != nil ||
		decoder.Decode(new(any)) != io.EOF || len(config.Peers) == 0 || len(config.Peers) > 32 {
		return nil, errors.New("expected a JSON file with 1 to 32 peers")
	}
	seen := make(map[string]bool)
	seenTokens := make(map[string]bool)
	if admin := strings.TrimSpace(os.Getenv("DIR2MCP_AUTH_TOKEN")); admin != "" {
		seenTokens[admin] = true
	}
	for i, p := range config.Peers {
		if !peerID.MatchString(p.ID) || seen[p.ID] || !peerID.MatchString(p.Publisher) || !peerID.MatchString(p.Share) ||
			p.TokenEnv == "DIR2MCP_AUTH_TOKEN" || !envName.MatchString(p.TokenEnv) || !validEndpoint(p.Endpoint, p.Share) {
			return nil, fmt.Errorf("invalid or duplicate peer at position %d: check id, publisher, share, token_env, and HTTPS endpoint (HTTP only on loopback)", i+1)
		}
		seen[p.ID] = true
		// Never send an administrative credential or reuse one consumer
		// credential for different endpoints.
		if token := strings.TrimSpace(os.Getenv(p.TokenEnv)); token != "" {
			if seenTokens[token] {
				return nil, errors.New("each share needs a distinct non-administrator credential")
			}
			seenTokens[token] = true
		}
	}
	return &Coordinator{peers: config.Peers, timeout: timeout}, nil
}

func validEndpoint(raw, share string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.EscapedPath() != "/shares/"+share+"/mcp" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())
}

func (c *Coordinator) Identities() []Identity {
	ids := make([]Identity, len(c.peers))
	for i, p := range c.peers {
		ids[i] = p.Identity
	}
	return ids
}

func (c *Coordinator) selectPeers(across []string) ([]peer, error) {
	if across == nil {
		return c.peers, nil
	}
	selected := make([]peer, 0, len(across))
	ids := make(map[string]bool)
	for _, id := range across {
		ids[id] = true
	}
	for _, p := range c.peers {
		if ids[p.ID] {
			selected = append(selected, p)
		}
	}
	if len(selected) == 0 || len(selected) != len(across) {
		return nil, errors.New("across must include one or more distinct configured peer IDs")
	}
	return selected, nil
}

// Search preserves configured order, independent of network timing. A failed
// peer is never indistinguishable from a healthy share returning no matches.
func (c *Coordinator) Search(ctx context.Context, q Query) (Result, error) {
	q.Query = strings.TrimSpace(q.Query)
	if q.Query == "" || utf8.RuneCountInString(q.Query) > 512 || q.K < 1 || q.K > 20 {
		return Result{}, errors.New("expected a query of 1 to 512 characters and k between 1 and 20")
	}
	selected, err := c.selectPeers(q.Across)
	if err != nil {
		return Result{}, err
	}
	result := Result{Peers: make([]PeerStatus, len(selected))}
	batches := make([][]Hit, len(selected))
	var wg sync.WaitGroup
	for i, p := range selected {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			ctx, cancel := context.WithTimeout(ctx, c.timeout)
			defer cancel()
			hits, status := p.search(ctx, q)
			result.Peers[i] = PeerStatus{ID: p.ID, Status: status, ElapsedMS: time.Since(start).Milliseconds(), Count: len(hits)}
			batches[i] = hits
		}()
	}
	wg.Wait()
	for _, p := range result.Peers {
		result.Partial = result.Partial || p.Status != "ok"
	}
	result.Hits, result.Ranking = c.rerank(ctx, q, batches)
	return result, nil
}
