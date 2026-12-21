package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	demo "github.com/elsefind/elsefind-cli/examples/federation"
	"github.com/spf13/cobra"
)

func newDemoCommand() *cobra.Command {
	var server string
	var port int
	var check bool
	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Search three synthetic archives on this computer",
		Long: "Run three temporary dir2mcp publishers and an Elsefind search UI on loopback. " +
			"Requires Python 3.8+ and a dir2mcp build with search shares. " +
			"No API keys or model downloads are needed. Press Ctrl-C to stop and remove the demo data.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			return runDemo(cmd, server, port, check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "Verify search, citations and access controls, then exit")
	cmd.Flags().IntVar(&port, "port", 8090, "Loopback port for the search UI")
	cmd.Flags().StringVar(&server, "dir2mcp", "", "Path to dir2mcp (default beside this executable, then on PATH)")
	return cmd
}

func runDemo(cmd *cobra.Command, server string, port int, check bool) (result error) {
	if port < 1 || port > 65535 {
		return errors.New("--port must be between 1 and 65535")
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the running CLI: %w", err)
	}
	if server == "" {
		server, err = exec.LookPath(filepath.Join(filepath.Dir(self), "dir2mcp"))
		if err != nil {
			server = "dir2mcp"
		}
	}
	path, err := exec.LookPath(server)
	if err != nil {
		return fmt.Errorf("cannot run %q: install dir2mcp with search shares or pass --dir2mcp PATH", server)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		return errors.New("install Python 3.8+ and put python3 on PATH to run the demo")
	}

	work, err := os.MkdirTemp("", "elsefind-demo-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(work); err != nil {
			result = errors.Join(result, fmt.Errorf("remove demo files: %w", err))
		}
	}()
	if err := os.CopyFS(work, demo.Files); err != nil {
		return fmt.Errorf("prepare demo fixtures: %w", err)
	}
	args := []string{"-I", "-u", "run.py", "--dir2mcp", path, "--elsefind", self, "--port", strconv.Itoa(port)}
	if check {
		args = append(args, "--check")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runner := exec.CommandContext(ctx, python, args...)
	runner.Dir = work
	runner.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "TMPDIR=" + work}
	runner.Stdout, runner.Stderr = cmd.OutOrStdout(), cmd.ErrOrStderr()
	// Let the runner shut down the coordinator and each publisher before removing their state.
	runner.Cancel = func() error { return runner.Process.Signal(syscall.SIGTERM) }
	runner.WaitDelay = 50 * time.Second
	if err := runner.Run(); err != nil {
		if ctx.Err() != nil && !check {
			return nil
		}
		return fmt.Errorf("demo failed: %w", err)
	}
	return nil
}
