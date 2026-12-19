package federation

import (
	"context"
	"math"
	"sort"
	"strings"
	"unicode"
)

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
}

// Interleave by local rank, then configured peer order for deterministic ties.
// Identical released excerpts share a row, never an asset identity. A snippet
// may have several owners or a different location in each recording.
func group(batches [][]Hit, k int) []Hit {
	hits := make([]Hit, 0)
	bySnippet := make(map[string]int)
	for rank := 0; rank < k; rank++ {
		for _, batch := range batches {
			if rank >= len(batch) {
				continue
			}
			h := batch[rank]
			key := strings.Join(strings.Fields(h.Snippet), " ")
			if i, ok := bySnippet[key]; ok {
				hits[i].Sources = append(hits[i].Sources, h.Sources...)
			} else {
				bySnippet[key] = len(hits)
				hits = append(hits, h)
			}
		}
	}
	return hits
}

// Use one BM25 model over the permitted candidate set. Raw scores from
// independent indexes have incompatible scales. If no terms match (e.g.
// semantic matches in another language), the interleaved order survives.
func bm25(query string, hits []Hit) {
	terms := words(query)
	df := make(map[string]int)
	for _, term := range terms {
		df[term] = 0
	}
	tf := make([]map[string]int, len(hits))
	lengths := make([]float64, len(hits))
	var total float64
	for i, hit := range hits {
		tokens := words(hit.Title + " " + hit.Snippet)
		lengths[i] = float64(len(tokens))
		total += lengths[i]
		tf[i] = make(map[string]int)
		for _, token := range tokens {
			if _, wanted := df[token]; !wanted {
				continue
			}
			if tf[i][token] == 0 {
				df[token]++
			}
			tf[i][token]++
		}
	}
	const k1, b = 1.2, 0.75
	n := float64(len(hits))
	avg := math.Max(total/n, 1)
	for i := range hits {
		norm := k1 * (1 - b + b*lengths[i]/avg)
		for _, term := range terms {
			freq := float64(tf[i][term])
			docs := float64(df[term])
			idf := math.Log(1 + (n-docs+0.5)/(docs+0.5))
			hits[i].Score += idf * freq * (k1 + 1) / (freq + norm)
		}
	}
}

func (c *Coordinator) rerank(ctx context.Context, q Query, batches [][]Hit) ([]Hit, string) {
	hits := group(batches, q.K)
	method := "bm25"
	if len(hits) == 0 {
		return hits, method
	}
	if c.tei != "" {
		if c.scoreTEI(ctx, q.Query, hits) {
			method = "tei"
		} else {
			method = "bm25_fallback"
		}
	}
	if method != "tei" {
		bm25(q.Query, hits)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return hits[:min(q.K, len(hits))], method
}
