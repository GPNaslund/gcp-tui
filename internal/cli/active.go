package cli

import (
	"fmt"
	"os"

	"github.com/charmbracelet/lipgloss"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// flagIdentity is the --identity override. Its default is identity.Unset rather
// than "" because "" is itself a meaningful value: `--identity=` means "run as
// me, ignore the config", which is not the same as not passing the flag.
var flagIdentity = identity.Unset

// activeIdentity is what the current invocation resolved to. It is set by
// applyIdentity and read by authorizeWrite, so the write gate can refuse while a
// read-only service account is in force.
var activeIdentity identity.Resolution

// bannerOut is where the "acting as" line goes. It is stderr, not out, so it
// never contaminates --json output or a piped stdout. Tests replace it.
var bannerOut = os.Stderr

var identityBannerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))

// applyIdentity resolves the identity for env, arms it for every subsequent
// gcloud and proxy invocation, and announces it. Every command that reaches
// gcloud or the proxy for a specific environment calls it right after resolving
// that environment, before any external call.
//
// An impersonation that some commands honour and others quietly skip would be
// worse than none at all: the operator would believe they were restricted when
// they were not. Pass a nil env for a call that is not scoped to one
// environment — the flag and the config default still apply.
//
// The announcement is not decoration: the whole point of impersonation is that
// the operator can tell which credential is doing the work, and the most
// dangerous state — running as your own full-access self — is the one that would
// otherwise be silent.
func applyIdentity(cfg *config.Config, env *config.Env) error {
	res, err := identity.Resolve(cfg, env, flagIdentity)
	if err != nil {
		return err
	}
	activeIdentity = res
	run.Impersonate = res.ServiceAccount()
	announceIdentity(res)
	return nil
}

// announceIdentity prints the one-line "acting as" banner, suppressed under
// --json so machine-readable output stays parseable even if a caller merges
// stderr into stdout.
func announceIdentity(res identity.Resolution) {
	if flagJSON {
		return
	}
	fmt.Fprintln(bannerOut, identityBannerStyle.Render("acting as "+res.Label()))
}
