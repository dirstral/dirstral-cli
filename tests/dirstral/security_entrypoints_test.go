package test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

// Both commands should use the existing private file without printing its
// contents on authentication failure or copying it to a new config directory.
func TestSmokeEntrypointCredentialSecurity(t *testing.T) {
	bin := buildEntryPoints(t)
	setTestConfigDir(t)
	t.Setenv("APPDATA", t.TempDir())
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(base, "dirstral")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	const marker = "local-test-marker-elsefind"
	data := []byte("DIR2MCP_AUTH_TOKEN=" + marker + "\n")
	path := filepath.Join(legacy, ".env.local")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"elsefind", "dirstral"} {
		t.Run(name, func(t *testing.T) {
			var seen atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer "+marker {
					seen.Store(true)
				}
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}))
			defer server.Close()
			exe := filepath.Join(bin, name)
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			cmd := exec.CommandContext(t.Context(), exe, "manifest", "--transport", "streamable-http", "--mcp", server.URL, "--verbose")
			cmd.Dir = bin
			// Isolate the child from real user credentials and proxy settings.
			cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME"), "APPDATA=" + os.Getenv("APPDATA")}
			out, err := cmd.CombinedOutput()
			if err == nil || !seen.Load() || !bytes.Contains(out, []byte("initialize failed")) {
				t.Fatal("expected a rejected initialization using the fixture credential")
			}
			if bytes.Contains(out, []byte(marker)) {
				t.Fatal("verbose diagnostics exposed the credential")
			}
			saved, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(saved, data) {
				t.Fatal("the legacy credential file changed")
			}
			if _, err := os.Stat(filepath.Join(base, "elsefind", ".env.local")); !os.IsNotExist(err) {
				t.Fatal("unexpected second credential file")
			}
		})
	}
}
