package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
	"unicode"

	"github.com/dirstral/dirstral-cli/internal/federation"
	"github.com/spf13/cobra"
)

//go:embed federation.html
var federationPage []byte

func newFederateCommand() *cobra.Command {
	var path, listen, tei string
	var timeout time.Duration
	var asJSON bool
	var q federation.Query
	cmd := &cobra.Command{
		Use:   "federate --peers peers.json [query]",
		Short: "Search independent archive shares or run a loopback search UI",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			if path == "" {
				return errors.New("--peers is required")
			}
			c, err := federation.Load(path, timeout)
			if err != nil {
				return err
			}
			if tei != "" {
				c, err = c.WithTEI(tei)
				if err != nil {
					return err
				}
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer cancel()
			if listen != "" {
				if len(args) != 0 || cmd.Flags().Changed("across") || cmd.Flags().Changed("k") || asJSON {
					return errors.New("with --listen, set the query, k and peer selection in the UI")
				}
				return serveFederation(ctx, c, listen, cmd.OutOrStdout())
			}
			q.Query = strings.Join(args, " ")
			result, err := c.Search(ctx, q)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
			}
			return WriteFederationReport(cmd.OutOrStdout(), result)
		},
	}
	cmd.Flags().StringVar(&path, "peers", "", "Trusted JSON peer configuration")
	cmd.Flags().StringSliceVar(&q.Across, "across", nil, "Comma-separated peer IDs (default all)")
	cmd.Flags().IntVar(&q.K, "k", 10, "Maximum results from each share and after reranking (1–20)")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "Per-peer deadline including initialization")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print results and peer status as JSON")
	cmd.Flags().StringVar(&tei, "tei", "", "Optional local TEI /rerank URL. Sends query, approved titles and excerpts to a loopback cross-encoder")
	cmd.Flags().StringVar(&listen, "listen", "", "Serve the search UI on a numeric loopback address, e.g. 127.0.0.1:8090")
	return cmd
}

// WriteFederationReport prints a text report and stops on the first write error.
func WriteFederationReport(out io.Writer, result federation.Result) error {
	if _, err := fmt.Fprintln(out, "Ranking:", result.Ranking); err != nil {
		return err
	}
	for _, p := range result.Peers {
		if _, err := fmt.Fprintf(out, "%s  %s  %d hits  %d ms\n", p.ID, p.Status, p.Count, p.ElapsedMS); err != nil {
			return err
		}
	}
	if result.Partial {
		if _, err := fmt.Fprintln(out, "Partial coverage. See peer status above."); err != nil {
			return err
		}
	}
	for i, h := range result.Hits {
		if _, err := fmt.Fprintf(out, "\n%d. %s (%.3f)\n%s\n", i+1, plain(h.Title), h.Score, plain(h.Snippet)); err != nil {
			return err
		}
		for _, source := range h.Sources {
			span, err := json.Marshal(source.Span)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "  [%s] %s/%s/%s@%s %s %s  %s • %s\n", source.Peer, source.Publisher, source.Share,
				plain(source.AssetID), plain(source.Revision), plain(source.RepType), span, plain(source.Owner), plain(source.License)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Peer-supplied values must not inject control sequences into a terminal.
func plain(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return ' '
		}
		return r
	}, value)
}

func serveFederation(ctx context.Context, c *federation.Coordinator, addr string, out io.Writer) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("--listen requires a numeric loopback address and port")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: FederationHandler(c, ln.Addr().String()), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 75 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	if _, err := fmt.Fprintf(out, "Dirstral search at http://%s/\n", ln.Addr()); err != nil {
		_ = ln.Close()
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// FederationHandler serves a local consumer with access to the operator's
// shares. Do not let a foreign page spend the operator's query budget.
func FederationHandler(c *federation.Coordinator, addr string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; font-src data:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		_, _ = w.Write(federationPage)
	})
	mux.HandleFunc("GET /api/peers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"peers": c.Identities()})
	})
	slots := make(chan struct{}, 8)
	mux.HandleFunc("POST /api/search", func(w http.ResponseWriter, r *http.Request) {
		typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || typ != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		q := federation.Query{K: 10}
		// Require an explicit selection. An omitted or null selection must never
		// broaden a browser search to all configured publishers.
		if decoder.Decode(&q) != nil || decoder.Decode(new(any)) != io.EOF || len(q.Across) == 0 {
			http.Error(w, "invalid search request", http.StatusBadRequest)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "too many searches", http.StatusTooManyRequests)
			return
		}
		result, err := c.Search(r.Context(), q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origin := r.Header.Get("Origin")
		if r.Host != addr || (origin != "" && origin != "http://"+addr) {
			http.Error(w, "foreign origin or host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
