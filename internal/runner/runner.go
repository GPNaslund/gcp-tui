// Package runner runs one command inside a Cloud SQL tunnel that exists only for
// as long as the command does.
package runner

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/proxy"
)

const (
	startTimeout = 20 * time.Second
	stopTimeout  = 5 * time.Second
	// readyLine is what cloud-sql-proxy v2 logs once it holds the port. Probing the
	// port instead would also succeed when another process holds it, and the
	// command would then send its login there.
	readyLine = "ready for new connections"
)

// Run starts the proxy for env, runs argv attached to this terminal with vars
// ("NAME=value") added to its environment, stops the proxy, and returns the
// command's exit code. The error covers only failures to get that far.
func Run(env config.Env, argv, vars []string) (int, error) {
	// The kernel ties the proxy's life to the thread that started it, so this
	// goroutine has to keep that thread until the proxy is gone.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Catch signals before anything starts, so none can leave a tunnel behind.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	t, err := open(env, sigs)
	if err != nil {
		return 0, err
	}
	defer t.close()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), vars...)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	tunnelDone := t.done
	for {
		select {
		case err := <-done:
			code, err := exitCode(err)
			if code != 0 {
				t.explain(os.Stderr)
			}
			return code, err
		case s := <-sigs:
			// Ctrl-C and a closed terminal reach the command directly, as part of
			// the same process group. Passing them on too would interrupt it twice, so
			// only SIGTERM, which is normally sent to one process, is passed on.
			if s == syscall.SIGTERM {
				_ = cmd.Process.Signal(s)
			}
		case <-tunnelDone:
			fmt.Fprintln(os.Stderr, "gcp-tui: the tunnel closed while the command was still running")
			tunnelDone = nil
		}
	}
}

func exitCode(err error) (int, error) {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return 0, err
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return exit.ExitCode(), nil
}

// tunnel is a running proxy. done is closed once the process has exited.
type tunnel struct {
	cmd  *exec.Cmd
	log  *tail
	done chan struct{}
}

func open(env config.Env, sigs <-chan os.Signal) (*tunnel, error) {
	t := &tunnel{cmd: proxy.Command(env), log: &tail{}, done: make(chan struct{})}
	ready := t.log.notify(readyLine)
	t.cmd.Stdout, t.cmd.Stderr = t.log, t.log
	t.cmd.SysProcAttr = proxyAttr()
	if err := t.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		_ = t.cmd.Wait()
		close(t.done)
	}()

	select {
	case <-ready:
		return t, nil
	case <-t.done:
		return nil, fmt.Errorf("the tunnel did not start:\n%s", t.log)
	case s := <-sigs:
		t.close()
		return nil, fmt.Errorf("stopped by %s before the command started", s)
	case <-time.After(startTimeout):
		t.close()
		return nil, fmt.Errorf("the tunnel was not ready after %s:\n%s", startTimeout, t.log)
	}
}

func (t *tunnel) close() {
	_ = t.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-t.done:
	case <-time.After(stopTimeout):
		_ = t.cmd.Process.Kill()
		<-t.done
	}
}

// explain prints the proxy's last lines. A refused database login shows up there
// and not in the command's own error.
func (t *tunnel) explain(w io.Writer) {
	if s := t.log.String(); s != "" {
		fmt.Fprintf(w, "gcp-tui: last lines from cloud-sql-proxy:\n%s\n", s)
	}
}

// tail keeps the end of what is written to it, and can announce a line.
type tail struct {
	mu    sync.Mutex
	buf   []byte
	want  string
	found chan struct{}
}

// notify returns a channel that closes once text has been written.
func (t *tail) notify(text string) <-chan struct{} {
	t.want, t.found = text, make(chan struct{})
	return t.found
}

const tailBytes = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if t.want != "" && bytes.Contains(t.buf, []byte(t.want)) {
		t.want = ""
		close(t.found)
	}
	if len(t.buf) > tailBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailBytes:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
