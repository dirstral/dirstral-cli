package test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Both entrypoints must work with existing installations. Checking the flag
// defaults exercises config loading without starting a server.
func TestSmokeElsefindAndLegacyCommand(t *testing.T) {
	bin := buildEntryPoints(t)
	setTestConfigDir(t)
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("DIRSTRAL_HOST_LISTEN", "")
	t.Setenv("DIRSTRAL_HOST_MCP_PATH", "/from-env")
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(base, "dirstral")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "config.toml"), []byte("[host]\nlisten = '127.0.0.1:9417'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"elsefind", "dirstral"} {
		exe := filepath.Join(bin, name)
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		for _, arg := range []string{"version", "--version"} {
			out, err := exec.CommandContext(t.Context(), exe, arg).CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), name+" version 0.0.0-dev") {
				t.Fatalf("%s %s: %v, output %q", name, arg, err, out)
			}
		}
		cmd := exec.CommandContext(t.Context(), exe, "server", "start", "--help")
		cmd.Dir = bin
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s help: %v", name, err)
		}
		for _, want := range []string{name + " server start", "127.0.0.1:9417", "/from-env"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("%s help missing %q", name, want)
			}
		}
	}
}

func buildEntryPoints(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../cmd/elsefind", "../../cmd/dirstral")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build entrypoints: %v\n%s", err, out)
	}
	return bin
}
