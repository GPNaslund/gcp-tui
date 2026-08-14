package cli

import (
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/identity"
)

// stubGate swaps the gate's injectable seams for the duration of one test and
// restores them via t.Cleanup. confirmMatch is the value confirmFn returns when
// it is reached (only relevant on a prod+TTY row).
func stubGate(t *testing.T, tty, yes, confirmMatch bool) {
	t.Helper()
	origTTY, origConfirm, origYes := stdinIsTTY, confirmFn, flagYes
	t.Cleanup(func() {
		stdinIsTTY, confirmFn, flagYes = origTTY, origConfirm, origYes
	})
	stdinIsTTY = func() bool { return tty }
	confirmFn = func(string) bool { return confirmMatch }
	flagYes = yes
}

func TestAuthorizeWriteMatrix(t *testing.T) {
	prod := config.Env{Name: "prod", Confirm: true}
	staging := config.Env{Name: "staging", Confirm: false}

	cases := []struct {
		name         string
		env          config.Env
		tty          bool
		yes          bool
		confirmMatch bool
		wantErr      bool
	}{
		// THE INVARIANT: prod off a TTY is refused even with --yes.
		{"prod no-TTY no-yes refused", prod, false, false, false, true},
		{"prod no-TTY WITH --yes still refused", prod, false, true, true, true},

		// prod on a TTY defers to confirmFn.
		{"prod TTY confirm matches", prod, true, false, true, false},
		{"prod TTY confirm mismatches", prod, true, false, false, true},
		{"prod TTY --yes does not bypass mismatch", prod, true, true, false, true},

		// non-prod: TTY always ok; no-TTY needs --yes.
		{"non-prod TTY ok", staging, true, false, false, false},
		{"non-prod no-TTY no-yes refused", staging, false, false, false, true},
		{"non-prod no-TTY WITH --yes ok", staging, false, true, false, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubGate(t, c.tty, c.yes, c.confirmMatch)
			err := authorizeWrite(c.env)
			if (err != nil) != c.wantErr {
				t.Fatalf("authorizeWrite(%+v) tty=%v yes=%v confirm=%v: err=%v, wantErr=%v",
					c.env, c.tty, c.yes, c.confirmMatch, err, c.wantErr)
			}
		})
	}
}

// TestAuthorizeWriteProdIgnoresYes is the safety-critical regression: --yes must
// never be sufficient to authorize a prod (Confirm=true) write off a terminal.
func TestAuthorizeWriteProdIgnoresYes(t *testing.T) {
	stubGate(t, false /*tty*/, true /*yes*/, true /*confirmMatch*/)
	if err := authorizeWrite(config.Env{Name: "prod", Confirm: true}); err == nil {
		t.Fatal("--yes authorized a prod write off a TTY; the prod invariant is broken")
	}
}

// stubIdentity arms a read-only identity for the duration of one test.
func stubReadOnlyIdentity(t *testing.T) {
	t.Helper()
	orig := activeIdentity
	t.Cleanup(func() { activeIdentity = orig })
	activeIdentity = identity.Resolution{
		Identity: &config.Identity{
			Name:           "readonly",
			ServiceAccount: "cli-readonly@p.iam.gserviceaccount.com",
			ReadOnly:       true,
		},
		Source: identity.SourceDefault,
	}
}

// A read-only identity refuses every write, on any environment, with any
// combination of terminal and --yes. This is the second wall: GCP would refuse
// the call regardless, and refusing here names the reason instead of returning
// an opaque 403.
func TestAuthorizeWriteReadOnlyIdentityRefusesEverything(t *testing.T) {
	prod := config.Env{Name: "prod", Confirm: true}
	staging := config.Env{Name: "staging"}

	for _, env := range []config.Env{prod, staging} {
		for _, tty := range []bool{true, false} {
			for _, yes := range []bool{true, false} {
				stubGate(t, tty, yes, true /*confirm would match*/)
				stubReadOnlyIdentity(t)
				err := authorizeWrite(env)
				if err == nil {
					t.Fatalf("read-only identity allowed a write to %q (tty=%v yes=%v)", env.Name, tty, yes)
				}
				if !strings.Contains(err.Error(), "read-only") {
					t.Errorf("refusal should name the read-only identity, got: %v", err)
				}
			}
		}
	}
}

// Opening a tunnel changes nothing in GCP, so a read-only identity must not
// block it — that workflow (point an agent at prod data safely) is the entire
// reason to run a read-only identity in the first place.
func TestAuthorizeTunnelIgnoresReadOnlyIdentity(t *testing.T) {
	stubGate(t, true /*tty*/, false, true /*confirm matches*/)
	stubReadOnlyIdentity(t)

	if err := authorizeTunnel(config.Env{Name: "staging"}); err != nil {
		t.Fatalf("a read-only identity blocked a non-prod tunnel: %v", err)
	}
	if err := authorizeTunnel(config.Env{Name: "prod", Confirm: true}); err != nil {
		t.Fatalf("a read-only identity blocked a confirmed prod tunnel: %v", err)
	}
}

// The prod gate must still apply to a tunnel: read-only or not, prod off a
// terminal never opens.
func TestAuthorizeTunnelStillGatesProd(t *testing.T) {
	stubGate(t, false /*tty*/, true /*yes*/, true)
	stubReadOnlyIdentity(t)
	if err := authorizeTunnel(config.Env{Name: "prod", Confirm: true}); err == nil {
		t.Fatal("a prod tunnel opened off a TTY; the prod invariant is broken")
	}
}
