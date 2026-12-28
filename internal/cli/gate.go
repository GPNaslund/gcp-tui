package cli

import (
	"fmt"
	"os"

	"github.com/mattn/go-isatty"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/gate"
)

// stdinIsTTY reports whether stdin is an interactive terminal. It is a package
// var so gate_test.go can stub it without a real terminal.
var stdinIsTTY = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }

// confirmFn is the interactive prod prompt. It is a package var so gate_test.go
// can stub it without reading real stdin.
var confirmFn = typedConfirm

// authorizeWrite decides whether a state-changing action on env may proceed.
//
// THE INVARIANT: --yes NEVER authorizes a confirm=true (prod) environment. A
// prod write is permitted only by an interactive typed confirmation on a TTY;
// off a TTY it is refused outright, even with --yes. This is what stops an agent
// (or any non-interactive caller) from mutating prod.
//
// A read-only active identity overrides all of it: the write is refused before
// anything else is considered, because GCP would refuse the call anyway and a
// named refusal beats an opaque PERMISSION_DENIED.
//
// Matrix:
//
//	read-only identity        -> error (no flag or terminal overrides it)
//	prod (Confirm)  + TTY     -> confirmFn(name): nil if it matches, else error
//	prod (Confirm)  + no TTY  -> error (refused even with --yes)
//	non-prod        + TTY     -> nil
//	non-prod        + no TTY  -> nil iff --yes, else error
//
// Reads never call this.
func authorizeWrite(env config.Env) error {
	return decide(env, activeIdentity.ReadOnly())
}

// authorizeTunnel gates starting a proxy. It applies the same prod typed
// confirmation as a write — a tunnel to prod is still a thing you should mean —
// but deliberately ignores the read-only identity rule: opening a tunnel changes
// nothing in GCP, and refusing it would break the exact workflow a read-only
// identity exists to enable (pointing an agent at prod data safely).
func authorizeTunnel(env config.Env) error {
	return decide(env, false)
}

func decide(env config.Env, readOnly bool) error {
	switch gate.Decide(env.Confirm, stdinIsTTY(), flagYes, readOnly) {
	case gate.Allow:
		return nil
	case gate.TypedConfirm:
		if !confirmFn(env.Name) {
			return fmt.Errorf("aborted: confirmation did not match %q", env.Name)
		}
		return nil
	default: // gate.Refuse
		if activeIdentity.ReadOnly() {
			return fmt.Errorf("refusing to write to %q: acting as read-only identity %q (%s). Rerun with --identity=<name> for a writable identity, or --identity= to use your own credentials",
				env.Name, activeIdentity.Identity.Name, activeIdentity.Identity.ServiceAccount)
		}
		if env.Confirm {
			return fmt.Errorf("refusing to write to protected environment %q without an interactive terminal; --yes does not apply to prod", env.Name)
		}
		return fmt.Errorf("refusing to write to %q non-interactively; pass --yes to authorize", env.Name)
	}
}
