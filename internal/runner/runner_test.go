//go:build unix

package runner

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/proxy/proxytest"
)

const addr = "127.0.0.1"

// The signal tests need gcp-tui and the script as real processes. The test binary
// plays both, picked by this variable.
const roleVar = "RUNNER_TEST_ROLE"

func TestMain(m *testing.M) {
	proxytest.Main()
	switch os.Getenv(roleVar) {
	case "gcp-tui":
		port, _ := strconv.Atoi(os.Getenv("TEST_PORT"))
		self, _ := os.Executable()
		code, err := Run(config.Env{Address: addr, Port: port, Instance: "p:r:i"}, []string{self}, []string{roleVar + "=script"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		os.Exit(code)
	case "script":
		script()
	}
	os.Exit(m.Run())
}

// script waits for a signal, then records how many it got and whether the tunnel
// still works while it cleans up.
func script() {
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	out := os.Getenv("TEST_OUT")
	_ = os.WriteFile(out, []byte("ready"), 0o600)
	s := <-sig
	time.Sleep(300 * time.Millisecond)
	count := 1 + len(sig)
	port, _ := strconv.Atoi(os.Getenv("TEST_PORT"))
	_ = os.WriteFile(out, fmt.Appendf(nil, "%s x%d tunnel=%v", s, count, proxytest.Listening(addr, port)), 0o600)
	os.Exit(7)
}

func testEnv(t *testing.T) config.Env {
	return config.Env{Address: addr, Port: proxytest.FreePort(t, addr), Instance: "p:r:i"}
}

func TestRunExitCode(t *testing.T) {
	proxytest.Install(t, "ok")
	for script, want := range map[string]int{"exit 0": 0, "exit 3": 3, "kill -TERM $$": 143} {
		env := testEnv(t)
		code, err := Run(env, []string{"sh", "-c", script}, nil)
		if err != nil || code != want {
			t.Errorf("%q: code %d, err %v; want %d", script, code, err, want)
		}
		if proxytest.Listening(addr, env.Port) {
			t.Errorf("%q: the tunnel is still open", script)
		}
	}
}

func TestRunCommandMissing(t *testing.T) {
	proxytest.Install(t, "ok")
	env := testEnv(t)
	if _, err := Run(env, []string{"/no/such/command"}, nil); err == nil {
		t.Error("no error for a command that does not exist")
	}
	if proxytest.Listening(addr, env.Port) {
		t.Error("the tunnel is still open")
	}
}

func TestRunProxyFails(t *testing.T) {
	proxytest.Install(t, "fail")
	ran := filepath.Join(t.TempDir(), "ran")
	_, err := Run(testEnv(t), []string{"touch", ran}, nil)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("the proxy's own reason is missing: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the command ran without a tunnel")
	}
}

// Another process on the port answers the readiness check. The command must not
// be started against it.
func TestRunForeignListener(t *testing.T) {
	proxytest.Install(t, "ok")
	ln, err := net.Listen("tcp", addr+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ran := filepath.Join(t.TempDir(), "ran")
	env := config.Env{Address: addr, Port: ln.Addr().(*net.TCPAddr).Port, Instance: "p:r:i"}
	if _, err := Run(env, []string{"touch", ran}, nil); err == nil {
		t.Error("no error although another process holds the port")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the command ran against another process's port")
	}
}

func startHelper(t *testing.T) (cmd *exec.Cmd, port int, out string) {
	t.Helper()
	proxytest.Install(t, "ok")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	port, out = proxytest.FreePort(t, addr), filepath.Join(t.TempDir(), "out")
	cmd = exec.Command(self)
	cmd.Env = append(os.Environ(), roleVar+"=gcp-tui", "TEST_PORT="+strconv.Itoa(port), "TEST_OUT="+out)
	// Its own group, so a signal to the group acts like Ctrl-C in a terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	eventually(t, "the script to start", func() bool { return read(out) == "ready" })
	return cmd, port, out
}

func read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("gave up waiting for %s", what)
}

func TestRunSignals(t *testing.T) {
	for name, send := range map[string]func(pid int) error{
		"interrupt":  func(pid int) error { return syscall.Kill(-pid, syscall.SIGINT) },
		"terminated": func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			cmd, port, out := startHelper(t)
			if err := send(cmd.Process.Pid); err != nil {
				t.Fatal(err)
			}
			stuck := time.AfterFunc(10*time.Second, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
			_ = cmd.Wait()
			stuck.Stop()
			if got := cmd.ProcessState.ExitCode(); got != 7 {
				t.Errorf("exit code %d, want the script's 7", got)
			}
			if got, want := read(out), name+" x1 tunnel=true"; got != want {
				t.Errorf("during cleanup: %q, want %q", got, want)
			}
			if proxytest.Listening(addr, port) {
				t.Error("the tunnel outlived the script")
			}
		})
	}
}

func TestRunSignalsKilled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux ties the proxy to gcp-tui's lifetime")
	}
	cmd, port, _ := startHelper(t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	eventually(t, "the tunnel to close", func() bool { return !proxytest.Listening(addr, port) })
}
