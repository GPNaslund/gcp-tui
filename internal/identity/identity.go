// Package identity resolves which service account this tool should impersonate
// for a given environment. It is pure — the analogue of package gate — so the
// rule that decides "what am I running as" lives in one place and every surface
// (CLI, cockpit, MCP server) reaches the same answer from the same inputs.
//
// Impersonation is the GCP-side half of the safety model. The write gate is our
// own check and only binds the code paths we wrote; an impersonated viewer-only
// service account cannot mutate anything at all, which is what makes it safe to
// hand this tool to an agent.
package identity

import (
	"fmt"

	"github.com/gpnaslund/gcp-tui/internal/config"
)

// Source records which rule produced the resolved identity, so a surface can
// tell the operator *why* they are running as what they are running as.
type Source string

const (
	SourceNone     Source = "none"     // no identity: your own gcloud credentials
	SourceOverride Source = "override" // the --identity flag or the cockpit picker
	SourceEnv      Source = "env"      // the environment's identity binding
	SourceDefault  Source = "default"  // config's default_identity
)

// Resolution is the outcome: the identity to impersonate (nil means run as
// yourself) and the rule that chose it.
type Resolution struct {
	Identity *config.Identity
	Source   Source
}

// ServiceAccount is the account to impersonate, empty when running as yourself.
func (r Resolution) ServiceAccount() string {
	if r.Identity == nil {
		return ""
	}
	return r.Identity.ServiceAccount
}

// ReadOnly reports whether the active identity is declared read-only. It is
// false when running unimpersonated: your own credentials carry whatever access
// they carry, and claiming otherwise would be a false assurance.
func (r Resolution) ReadOnly() bool {
	return r.Identity != nil && r.Identity.ReadOnly
}

// Label is the one-line description shown in the cockpit header, the CLI banner
// and MCP status. Unimpersonated is spelled out rather than left blank, because
// "running as your full-access self" is the state most worth noticing.
func (r Resolution) Label() string {
	if r.Identity == nil {
		return "you — full access"
	}
	if r.Identity.ReadOnly {
		return r.Identity.ServiceAccount + " (read-only)"
	}
	return r.Identity.ServiceAccount
}

// Explain says which rule won, for `identity show` and the inspector.
func (r Resolution) Explain() string {
	switch r.Source {
	case SourceOverride:
		return "selected for this session"
	case SourceEnv:
		return "bound to this environment"
	case SourceDefault:
		return "config default_identity"
	default:
		return "no identity configured"
	}
}

// Resolve picks the identity for env, in precedence order: an explicit override
// (the --identity flag or the cockpit picker), then the environment's own
// binding, then the config-wide default, then none.
//
// A name that is not declared in the config is an error rather than a silent
// fall-through to the next rule. Falling through would silently escalate: ask
// for the read-only identity, typo it, and quietly get your own admin
// credentials instead. This fails closed.
//
// override may be Unset to mean "no override given"; passing an explicit empty
// string via ExplicitNone selects unimpersonated deliberately.
func Resolve(cfg *config.Config, env *config.Env, override string) (Resolution, error) {
	switch override {
	case Unset:
		// fall through to the config-driven rules
	case ExplicitNone:
		return Resolution{Source: SourceNone}, nil
	default:
		id, ok := cfg.FindIdentity(override)
		if !ok {
			return Resolution{}, fmt.Errorf("unknown identity %q; declare it as an [[identity]] in the config or run `gcp-tui identity setup`", override)
		}
		return Resolution{Identity: id, Source: SourceOverride}, nil
	}

	if env != nil && env.Identity != "" {
		id, ok := cfg.FindIdentity(env.Identity)
		if !ok {
			return Resolution{}, fmt.Errorf("environment %q binds unknown identity %q; declare it as an [[identity]] in the config", env.Name, env.Identity)
		}
		return Resolution{Identity: id, Source: SourceEnv}, nil
	}

	if cfg.DefaultIdentity != "" {
		id, ok := cfg.FindIdentity(cfg.DefaultIdentity)
		if !ok {
			return Resolution{}, fmt.Errorf("default_identity names unknown identity %q; declare it as an [[identity]] in the config", cfg.DefaultIdentity)
		}
		return Resolution{Identity: id, Source: SourceDefault}, nil
	}

	return Resolution{Source: SourceNone}, nil
}

const (
	// Unset means no override was given, so the config rules apply. It is a
	// sentinel rather than "" because "" is itself a meaningful choice.
	Unset = "\x00unset"
	// ExplicitNone means the caller deliberately asked to run unimpersonated
	// (`--identity=` on the CLI, "me" in the cockpit picker).
	ExplicitNone = ""
)
