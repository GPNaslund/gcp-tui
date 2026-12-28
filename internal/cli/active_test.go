package cli

import (
	"os"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

func TestImpersonationFor_resolvedIdentityWins(t *testing.T) {
	cfg := &config.Config{Identities: []config.Identity{{Name: "ro", ServiceAccount: "ro@p.iam.gserviceaccount.com"}}}
	res := identity.Resolution{Identity: &cfg.Identities[0], Source: identity.SourceEnv}

	if got := impersonationFor(cfg, res); got != "ro@p.iam.gserviceaccount.com" {
		t.Errorf("impersonationFor = %q", got)
	}
}

// "No identity" while identities exist means the operator, enforced against
// gcloud's ambient setting rather than deferring to it.
func TestImpersonationFor_noneWithIdentitiesDeclaredIsExplicit(t *testing.T) {
	cfg := &config.Config{Identities: []config.Identity{{Name: "ro", ServiceAccount: "ro@p.iam.gserviceaccount.com"}}}

	if got := impersonationFor(cfg, identity.Resolution{Source: identity.SourceNone}); got != run.NoImpersonation {
		t.Errorf("impersonationFor = %q, want run.NoImpersonation", got)
	}
}

// With nothing declared, gcp-tui is not managing identity and must not override
// a property the operator set for themselves.
func TestImpersonationFor_noneWithoutIdentitiesLeavesAmbientAlone(t *testing.T) {
	if got := impersonationFor(&config.Config{}, identity.Resolution{Source: identity.SourceNone}); got != "" {
		t.Errorf("impersonationFor = %q, want empty", got)
	}
}

func TestWithEnvIdentity_usesEachEnvsOwnBindingAndRestores(t *testing.T) {
	cfg := &config.Config{
		Identities: []config.Identity{
			{Name: "staging-ro", ServiceAccount: "ro@staging.iam.gserviceaccount.com", ReadOnly: true},
			{Name: "prod-ro", ServiceAccount: "ro@prod.iam.gserviceaccount.com", ReadOnly: true},
		},
		Envs: []config.Env{
			{Name: "staging", Project: "staging", Identity: "staging-ro"},
			{Name: "production", Project: "prod", Identity: "prod-ro"},
		},
	}
	origFlag, origImp, origBanner := flagIdentity, run.Impersonate, bannerOut
	t.Cleanup(func() { flagIdentity, run.Impersonate, bannerOut = origFlag, origImp, origBanner })
	flagIdentity = identity.Unset
	run.Impersonate = "sentinel"
	bannerOut = devNull(t)

	var seen []string
	for i := range cfg.Envs {
		if err := withEnvIdentity(cfg, &cfg.Envs[i], func() error {
			seen = append(seen, run.Impersonate)
			return nil
		}); err != nil {
			t.Fatalf("withEnvIdentity: %v", err)
		}
	}

	if len(seen) != 2 || seen[0] != "ro@staging.iam.gserviceaccount.com" || seen[1] != "ro@prod.iam.gserviceaccount.com" {
		t.Errorf("each env should use its own credential, got %v", seen)
	}
	if run.Impersonate != "sentinel" {
		t.Errorf("previous impersonation not restored: %q", run.Impersonate)
	}
}

// devNull gives the banner somewhere to go that is not the test output.
func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}
