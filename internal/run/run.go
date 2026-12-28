// Package run executes external commands and echoes each one before it runs.
// Transparency is a design principle: nothing this tool does to your gcloud or
// Cloud SQL state should be hidden, because it can reach production.
package run

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var cmdStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))

// DryRun, when true, makes Output/OutputInput/Inherit print the plain command
// and return ErrDryRun without executing anything.
var DryRun bool

// ErrDryRun is returned by Output/OutputInput/Inherit when DryRun is true.
var ErrDryRun = errors.New("dry run: command not executed")

// Impersonate is the service account every gcloud invocation runs as, or empty
// to use the caller's own gcloud credentials. Each surface (CLI, cockpit, MCP
// server) resolves it once at entry, the same way DryRun is set.
//
// It lives here rather than being threaded through the gcloud adapters because
// this is the single choke point every gcloud call already passes through, and
// because the flag it produces then appears in the echoed command line for free
// — so the identity a command runs as is never hidden from the operator.
var Impersonate string

// NoImpersonation means "run as the caller's own credentials, and say so to
// gcloud explicitly".
//
// It exists because empty and unset are not the same thing once the operator
// sets gcloud's own auth/impersonate_service_account property (or the matching
// CLOUDSDK_ env var), which is the recommended posture: it makes every gcloud
// call impersonate, including the ones this tool never sees. With that set,
// omitting the flag no longer means "as you" — it means "as whatever gcloud was
// configured to be". A command that resolved to no identity and announced
// "acting as you — full access" would then be lying in the one direction that
// matters.
//
// Passing the flag with an empty value overrides the property for that
// invocation, because gcloud resolves flags above properties.
const NoImpersonation = "\x00none"

// impersonationFlag is the gcloud (and cloud-sql-proxy) flag name for running as
// a service account.
const impersonationFlag = "--impersonate-service-account"

// withImpersonation appends the impersonation flag to a gcloud invocation.
//
// It is skipped for `gcloud auth ...` and `gcloud config ...`: those subcommands
// manage the credential and the settings that impersonation is drawn *from*, so
// impersonating there is either meaningless (auth list) or actively breaks the
// flow (auth login). `config get auth/impersonate_service_account` is the sharp
// case — the flag overrides the very property being read, so the answer would
// always be the flag's own value rather than what is configured. The
// verification probe that does want the flag passes it explicitly as an ordinary
// argument rather than relying on this. `gcp-tui gcloud` puts --project first, so
// the flag is always added there.
func withImpersonation(name string, args []string) []string {
	if Impersonate == "" || name != "gcloud" || len(args) == 0 || args[0] == "auth" || args[0] == "config" {
		return args
	}
	sa := Impersonate
	if sa == NoImpersonation {
		sa = ""
	}
	// Before a "--", since gcloud hands everything after it to another program. An
	// identity placed there would be lost, and the call would run as the operator.
	end := len(args)
	if i := slices.Index(args, "--"); i >= 0 {
		end = i
	}
	return slices.Concat(args[:end], []string{impersonationFlag + "=" + sa}, args[end:])
}

// Env is extra environment for a single invocation, in "K=V" form. It exists
// for the one case that needs it: pointing a gcloud call at a different gcloud
// home with CLOUDSDK_CONFIG, which is a per-command decision rather than a
// process-wide one. The assignments are echoed as a prefix on the command line,
// so a command that runs against another config directory says so.
type Env []string

func (e Env) prefix() string {
	if len(e) == 0 {
		return ""
	}
	return strings.Join(e, " ") + " "
}

func (e Env) apply(cmd *exec.Cmd) *exec.Cmd {
	if len(e) > 0 {
		cmd.Env = append(os.Environ(), e...)
	}
	return cmd
}

// OutputEnv is Output with extra environment. See Env.
func OutputEnv(env Env, name string, args ...string) ([]byte, error) {
	args = withImpersonation(name, args)
	if DryRun {
		printDryRun(env.prefix()+name, args...)
		return nil, ErrDryRun
	}
	Echo(env.prefix()+name, args...)
	return runCaptured(env.apply(exec.Command(name, args...)))
}

// InheritEnv is Inherit with extra environment. See Env.
func InheritEnv(env Env, name string, args ...string) error {
	args = withImpersonation(name, args)
	if DryRun {
		printDryRun(env.prefix()+name, args...)
		return ErrDryRun
	}
	Echo(env.prefix()+name, args...)
	cmd := env.apply(exec.Command(name, args...))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// DryRunOut is where dry-run command lines are printed. Tests replace it.
var DryRunOut io.Writer = os.Stdout

// printDryRun prints "name args..." to dryRunOut with no ANSI styling.
func printDryRun(name string, args ...string) {
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	fmt.Fprintln(DryRunOut, line)
}

// Echo prints the exact command that is about to run, to stderr, dimmed.
func Echo(name string, args ...string) {
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	fmt.Fprintln(os.Stderr, cmdStyle.Render("$ "+line))
}

// Output runs a command, echoing it first, and returns its stdout. On failure
// the command's stderr is folded into the returned error (see runCaptured).
func Output(name string, args ...string) ([]byte, error) {
	args = withImpersonation(name, args)
	if DryRun {
		printDryRun(name, args...)
		return nil, ErrDryRun
	}
	Echo(name, args...)
	return runCaptured(exec.Command(name, args...))
}

// OutputInput runs a command with input piped to its stdin, echoing only the
// command — never the input. Use this for secret payloads so the value is never
// visible in the process list or the echoed command line.
func OutputInput(input []byte, name string, args ...string) ([]byte, error) {
	args = withImpersonation(name, args)
	if DryRun {
		printDryRun(name, args...)
		return nil, ErrDryRun
	}
	Echo(name, args...)
	cmd := exec.Command(name, args...)
	cmd.Stdin = bytes.NewReader(input)
	return runCaptured(cmd)
}

// runCaptured runs cmd and returns its stdout, folding the command's stderr into
// the error when it fails. The caller has already echoed the command (see Echo),
// so transparency is preserved; this only changes where a failure's stderr goes
// — into the returned error rather than only to this process's stderr. That
// matters for the MCP server: an agent sees a tool's error but never the
// server's stderr, so without this it would get a bare "exit status 1" with no
// hint of the real cause (an expired token, a missing instance, a denied call).
func runCaptured(cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
	}
	return out, err
}

// Inherit runs a command wired to the current terminal, for interactive flows
// such as `gcloud auth login`. It blocks until the command exits.
func Inherit(name string, args ...string) error {
	args = withImpersonation(name, args)
	if DryRun {
		printDryRun(name, args...)
		return ErrDryRun
	}
	Echo(name, args...)
	cmd := exec.Command(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
