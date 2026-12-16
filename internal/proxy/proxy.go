// Package proxy launches the Cloud SQL Auth Proxy bound to an environment's
// reserved loopback slot, under a colored banner, for the lifetime of the
// session.
package proxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// SlotBusy reports whether something already listens on the env's reserved
// address:port. A live listener means a stale proxy or a foreign process
// squatting the slot; either way we refuse to start a second tunnel there.
func SlotBusy(e config.Env) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", e.Address, e.Port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// FreeSlot returns e bound to a port that is free right now: its reserved port
// when possible, otherwise another one on the same address, so the address still
// names the environment. Ports reserved by any of envs are never borrowed.
func FreeSlot(e config.Env, envs []config.Env) (config.Env, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(e.Address, strconv.Itoa(e.Port)))
	if err == nil {
		return e, ln.Close()
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return e, fmt.Errorf("cannot bind %s:%d: %w", e.Address, e.Port, err)
	}
	for range 20 {
		ln, err := net.Listen("tcp", net.JoinHostPort(e.Address, "0"))
		if err != nil {
			return e, err
		}
		port := ln.Addr().(*net.TCPAddr).Port
		if err := ln.Close(); err != nil {
			return e, err
		}
		if !reserved(e.Address, port, envs) {
			e.Port = port
			return e, nil
		}
	}
	return e, fmt.Errorf("no free port on %s", e.Address)
}

func reserved(address string, port int, envs []config.Env) bool {
	for _, o := range envs {
		if o.Address == address && o.Port == port {
			return true
		}
	}
	return false
}

// ListenerPIDs returns the PIDs of processes listening on the env's reserved
// address:port, using lsof. An empty slice means the slot is free. Returns an
// error only if lsof is absent from PATH; a non-zero lsof exit (no matches) is
// treated as the free case, not an error.
func ListenerPIDs(e config.Env) ([]int, error) {
	if _, err := exec.LookPath("lsof"); err != nil {
		return nil, fmt.Errorf("lsof not found on PATH; cannot locate the listener on %s:%d", e.Address, e.Port)
	}
	out, _ := exec.Command(
		"lsof", "-nP",
		fmt.Sprintf("-iTCP@%s:%d", e.Address, e.Port),
		"-sTCP:LISTEN", "-t",
	).Output()
	return parsePIDs(string(out)), nil
}

// parsePIDs parses the output of `lsof -t` (bare PIDs, one per line) into
// []int. Blank lines and non-numeric lines are silently skipped. This is the
// pure, unit-testable core of ListenerPIDs.
func parsePIDs(out string) []int {
	var pids []int
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		n, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		pids = append(pids, n)
	}
	return pids
}

func banner(e config.Env) string {
	color := lipgloss.Color("10") // green
	tag := "STAGING / NON-PROD"
	if e.Confirm {
		color = lipgloss.Color("9") // red
		tag = "PRODUCTION"
	}
	style := lipgloss.NewStyle().
		Background(color).
		Foreground(lipgloss.Color("0")).
		Bold(true).
		Padding(0, 1)
	return style.Render(fmt.Sprintf("%s  %s  ->  %s:%d", tag, e.Instance, e.Address, e.Port))
}

// Command builds the cloud-sql-proxy invocation for an environment, wired to the
// current terminal. Callers run it directly (Start) or hand it to the TUI via
// tea.ExecProcess.
//
// When an identity is active the proxy is impersonated too, not just the gcloud
// calls: the proxy authenticates with ADC in its own right, so without this the
// tunnel would still be opened by the operator's own credentials — and for an
// iam_auth environment the database session itself would be the wrong identity.
func Command(e config.Env) *exec.Cmd {
	args := []string{"--address", e.Address, "--port", strconv.Itoa(e.Port)}
	if e.IAMAuth {
		args = append(args, "--auto-iam-authn")
	}
	// NoImpersonation is gcloud's marker for "override the ambient setting". The
	// proxy has no ambient setting, so leaving the flag out already means "as you".
	if run.Impersonate != "" && run.Impersonate != run.NoImpersonation {
		args = append(args, "--impersonate-service-account", run.Impersonate)
	}
	args = append(args, e.Instance)
	cmd := exec.Command("cloud-sql-proxy", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd
}

// Start launches cloud-sql-proxy bound to the env's reserved slot, streaming its
// output under a banner, and blocks until interrupted (Ctrl-C), which tears the
// tunnel down cleanly.
func Start(e config.Env) error {
	if run.DryRun {
		fmt.Println(strings.Join(Command(e).Args, " "))
		return run.ErrDryRun
	}
	if SlotBusy(e) {
		return fmt.Errorf("refusing to start: %s:%d already has a listener (stale proxy or another process); free it first", e.Address, e.Port)
	}

	cmd := Command(e)
	fmt.Println(banner(e))
	run.Echo("cloud-sql-proxy", cmd.Args[1:]...)
	if err := cmd.Start(); err != nil {
		return err
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case <-sig:
		fmt.Println("\nshutting down tunnel...")
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-done
		return nil
	case err := <-done:
		return err
	}
}

// StartBackground launches cloud-sql-proxy bound to the env's reserved slot as a
// non-blocking child process, streaming its combined stdout+stderr through a pipe
// the caller reads. Unlike Start it does not Wait — the caller owns the returned
// cmd's lifetime (it must Wait on it elsewhere and SIGTERM it on shutdown) and
// must Close the returned reader. The caller MUST drain the reader continuously,
// or the pipe fills and the proxy blocks on write. Multiple background tunnels
// can run at once.
//
// Both cmd.Stdout and cmd.Stderr are wired to a single os.Pipe write end so the
// proxy's output is interleaved in order. After Start the parent closes its copy
// of the write end (the child keeps its own dup), so the reader gets EOF when the
// proxy exits and the read loop terminates instead of blocking forever.
func StartBackground(e config.Env) (*exec.Cmd, io.ReadCloser, error) {
	if SlotBusy(e) {
		return nil, nil, fmt.Errorf("refusing to start: %s:%d already has a listener (stale proxy or another process); free it first", e.Address, e.Port)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}

	cmd := Command(e)
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, nil, err
	}
	// The child inherited its own dup of the write end on Start; the parent must
	// close its copy so the reader sees EOF once the proxy exits (otherwise the
	// read loop blocks on a write end that never closes).
	_ = pw.Close()
	return cmd, pr, nil
}
