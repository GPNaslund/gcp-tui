// Package mcpserver exposes gcp-tui's environment-scoped operations as Model
// Context Protocol tools over stdio, so an agent can drive the same read surface
// the CLI offers. It calls the internal packages directly rather than shelling
// out to the binary, and routes every write through the shared write gate
// (internal/gate). Because an MCP server has no interactive terminal, that gate
// structurally refuses every write to a protected (confirm=true / prod)
// environment: an agent can read freely but can never mutate prod.
package mcpserver

import (
	"context"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/gate"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// version is reported to clients in the server implementation info.
const version = "0.1.0"

const instructions = `gcp-tui exposes read-only inspection of configured Cloud SQL environments and a
small set of gated writes.

Reads are always allowed. Call list_environments first to discover environment
names and which are protected (confirm=true).

Writes (backups_create, secrets_set) are gated: a protected environment can
never be written through this server, because the gate requires an interactive
terminal that an MCP server does not have. A non-prod write also requires
authorize=true on the call. Secret values you pass to secrets_set travel through
this conversation; do not use it for values that must stay hidden from the agent.

Each environment may run as an impersonated service account, reported as
identity/service_account/read_only by list_environments and status. When an
environment's identity is read_only, writes to it are refused here and would be
denied by GCP regardless; authorize=true does not override it. You cannot choose
or change the identity — it comes from the operator's config.`

// Run builds the MCP server and serves it on stdio until the client disconnects
// or ctx is cancelled. Stdout is reserved for the JSON-RPC transport: tool
// handlers capture subprocess output and never print to it. Dry-run is forced
// off because it would print command lines to stdout and corrupt the transport.
func Run(ctx context.Context) error {
	run.DryRun = false
	return newServer().Run(ctx, &mcp.StdioTransport{})
}

// newServer constructs the server with all tools registered, without running it.
// Split out from Run so tests can drive it over an in-memory transport.
func newServer() *mcp.Server {
	s := mcp.NewServer(
		&mcp.Implementation{Name: "gcp-tui", Version: version},
		&mcp.ServerOptions{Instructions: instructions},
	)
	registerTools(s)
	return s
}

// envMu serialises environment-scoped tool calls. Impersonation is armed
// process-wide (run.Impersonate), and different environments can bind different
// identities, so two handlers running concurrently could otherwise execute
// gcloud under each other's credentials. Serialising is the right trade here:
// these handlers shell out to gcloud, so they are latency-bound anyway, and
// correctness about *which identity ran a call* is the whole point of the
// feature.
var envMu sync.Mutex

// activeIdentity is the identity armed for the call currently holding envMu.
// Guarded by envMu.
var activeIdentity identity.Resolution

// findEnv loads the config, resolves one environment by name, and arms the
// identity that environment runs as. It takes envMu, which the caller MUST
// release with releaseEnv — every handler defers it immediately.
//
// The identity is resolved server-side from the config alone. No tool takes an
// identity argument: letting an agent name its own credential would hand it the
// escalation this feature exists to prevent.
func findEnv(name string) (*config.Env, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	env, ok := cfg.Find(name)
	if !ok {
		return nil, fmt.Errorf("no environment %q; call list_environments to see configured ones", name)
	}

	envMu.Lock()
	res, err := identity.Resolve(cfg, env, identity.Unset)
	if err != nil {
		envMu.Unlock()
		return nil, err
	}
	activeIdentity = res
	run.Impersonate = res.ServiceAccount()
	return env, nil
}

// releaseEnv disarms the identity and releases envMu. Disarming matters: a
// leaked run.Impersonate would silently apply to whatever ran next.
func releaseEnv() {
	run.Impersonate = ""
	activeIdentity = identity.Resolution{}
	envMu.Unlock()
}

// authorize applies the write gate in the non-interactive MCP context. An MCP
// server has no terminal, so interactive is always false: a protected (prod)
// environment is therefore always refused, and a non-prod write proceeds only
// when the caller passed authorize=true.
//
// A read-only active identity refuses on top of that, and admits no override:
// authorize=true is the agent asserting intent, not permission. Must be called
// while holding envMu (i.e. between findEnv and releaseEnv).
func authorize(env config.Env, agentAuthorized bool) error {
	switch gate.Decide(env.Confirm, false /*interactive*/, agentAuthorized, activeIdentity.ReadOnly()) {
	case gate.Allow:
		return nil
	default: // Refuse — TypedConfirm is unreachable without a terminal
		if activeIdentity.ReadOnly() {
			return fmt.Errorf("environment %q runs as read-only identity %q (%s); writes through it are refused, and GCP would deny them regardless — authorize=true does not apply",
				env.Name, activeIdentity.Identity.Name, activeIdentity.Identity.ServiceAccount)
		}
		if env.Confirm {
			return fmt.Errorf("environment %q is protected (confirm=true); writes to it are refused over MCP — a prod write requires a human typing the environment name at a real terminal", env.Name)
		}
		return fmt.Errorf("write to %q requires explicit authorization; call again with authorize=true", env.Name)
	}
}

// resolveProfile selects the requested profile, or the only one when the
// environment has exactly one and none was named.
func resolveProfile(env *config.Env, name string) (*config.Profile, error) {
	if name != "" {
		p, ok := env.FindProfile(name)
		if !ok {
			return nil, fmt.Errorf("no profile %q on %q", name, env.Name)
		}
		return p, nil
	}
	switch len(env.Profiles) {
	case 0:
		return nil, fmt.Errorf("no profiles on %q", env.Name)
	case 1:
		return &env.Profiles[0], nil
	default:
		return nil, fmt.Errorf("%q has multiple profiles; name one", env.Name)
	}
}
