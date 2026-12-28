package identity

import (
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
)

func testCfg() *config.Config {
	return &config.Config{
		DefaultIdentity: "readonly",
		Identities: []config.Identity{
			{Name: "readonly", ServiceAccount: "cli-readonly@p.iam.gserviceaccount.com", ReadOnly: true},
			{Name: "admin", ServiceAccount: "cli-admin@p.iam.gserviceaccount.com"},
		},
		Envs: []config.Env{
			{Name: "staging"},
			{Name: "prod", Confirm: true, Identity: "admin"},
		},
	}
}

func TestResolvePrecedence(t *testing.T) {
	cfg := testCfg()
	staging, _ := cfg.Find("staging")
	prod, _ := cfg.Find("prod")

	tests := []struct {
		name       string
		env        *config.Env
		override   string
		wantSA     string
		wantSource Source
		wantRO     bool
	}{
		{
			name:       "override beats everything",
			env:        prod, // binds "admin"
			override:   "readonly",
			wantSA:     "cli-readonly@p.iam.gserviceaccount.com",
			wantSource: SourceOverride,
			wantRO:     true,
		},
		{
			name:       "explicit none beats the env binding and the default",
			env:        prod,
			override:   ExplicitNone,
			wantSA:     "",
			wantSource: SourceNone,
		},
		{
			name:       "env binding beats the default",
			env:        prod,
			override:   Unset,
			wantSA:     "cli-admin@p.iam.gserviceaccount.com",
			wantSource: SourceEnv,
		},
		{
			name:       "default applies when the env binds nothing",
			env:        staging,
			override:   Unset,
			wantSA:     "cli-readonly@p.iam.gserviceaccount.com",
			wantSource: SourceDefault,
			wantRO:     true,
		},
		{
			name:       "no env at all still gets the default",
			env:        nil,
			override:   Unset,
			wantSA:     "cli-readonly@p.iam.gserviceaccount.com",
			wantSource: SourceDefault,
			wantRO:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(cfg, tt.env, tt.override)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got.ServiceAccount() != tt.wantSA {
				t.Errorf("service account = %q, want %q", got.ServiceAccount(), tt.wantSA)
			}
			if got.Source != tt.wantSource {
				t.Errorf("source = %q, want %q", got.Source, tt.wantSource)
			}
			if got.ReadOnly() != tt.wantRO {
				t.Errorf("read-only = %v, want %v", got.ReadOnly(), tt.wantRO)
			}
		})
	}
}

func TestResolveEmptyConfigRunsAsYou(t *testing.T) {
	got, err := Resolve(&config.Config{}, &config.Env{Name: "staging"}, Unset)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Identity != nil || got.Source != SourceNone {
		t.Errorf("a config with no identities must resolve to none, got %+v", got)
	}
	if got.ReadOnly() {
		t.Error("unimpersonated must not claim to be read-only")
	}
}

// An unknown name must be an error, never a fall-through to the next rule: a
// typo'd --identity=readonly silently running as your own admin account is the
// exact escalation this package exists to prevent.
func TestResolveUnknownNamesFailClosed(t *testing.T) {
	cfg := testCfg()

	if _, err := Resolve(cfg, nil, "typo"); err == nil {
		t.Error("unknown override must error, not fall back to the default")
	}

	env := &config.Env{Name: "staging", Identity: "gone"}
	if _, err := Resolve(cfg, env, Unset); err == nil {
		t.Error("unknown env binding must error, not fall back to the default")
	}

	bad := &config.Config{DefaultIdentity: "missing"}
	if _, err := Resolve(bad, nil, Unset); err == nil {
		t.Error("unknown default_identity must error, not silently run unimpersonated")
	}
}

func TestLabelNamesTheRiskyState(t *testing.T) {
	none, _ := Resolve(&config.Config{}, nil, Unset)
	if !strings.Contains(none.Label(), "full access") {
		t.Errorf("unimpersonated label should call out full access, got %q", none.Label())
	}
	ro, _ := Resolve(testCfg(), nil, "readonly")
	if !strings.Contains(ro.Label(), "read-only") {
		t.Errorf("read-only label should say so, got %q", ro.Label())
	}
}
