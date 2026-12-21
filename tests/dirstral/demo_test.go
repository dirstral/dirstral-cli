package test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSmokeDemoCommand(t *testing.T) {
	bin := buildEntryPoints(t)
	work := t.TempDir()
	for _, name := range []string{"elsefind", "dirstral"} {
		exe := filepath.Join(bin, name)
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		for _, tc := range []struct {
			args []string
			want string
			ok   bool
		}{
			{[]string{"--help"}, name + " demo", true},
			{[]string{"--port", "65536"}, "--port must be", false},
			{[]string{"--check"}, "--dir2mcp PATH", false},
			{[]string{"--dir2mcp", exe}, "python3 on PATH", false},
		} {
			cmd := exec.CommandContext(t.Context(), exe, append([]string{"demo"}, tc.args...)...)
			cmd.Dir = work
			cmd.Env = []string{"PATH=" + work, "HOME=" + work}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%s demo %v: got %q (%v), want %q", name, tc.args, out, err, tc.want)
			}
		}
	}
}

// Supply the matching server for an acceptance run with only the packaged
// executables, Python and a clean working directory. No source paths are passed.
func TestPackagedDemo(t *testing.T) {
	server := os.Getenv("DIR2MCP_BINARY")
	if server == "" {
		t.Skip("set DIR2MCP_BINARY to run the three-publisher acceptance test")
	}
	server, err := filepath.Abs(server)
	if err != nil {
		t.Fatal(err)
	}
	bin := buildEntryPoints(t)
	work := t.TempDir()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "elsefind"), "demo", "--check", "--dir2mcp", server, "--port", port)
	cmd.Dir = work
	cmd.Env = append(cmd.Environ(), "TMPDIR="+work, "TEMP="+work, "TMP="+work)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "PASS provenance, scope, deduplication, revocation, quotas, outage and recovery") {
		t.Fatalf("packaged demo: %v\n%s", err, out)
	}
	if files, err := os.ReadDir(work); err != nil || len(files) != 0 {
		t.Fatalf("demo should remove temporary files: %v, %v", files, err)
	}
}
