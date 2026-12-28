package doctor

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/gcloud"
)

// stubProbes replaces every outside-world lookup with fixed answers and
// restores the originals afterwards. The zero value is the safest possible
// world: ambient impersonation set to a read-only account, impersonated ADC,
// no roles anywhere.
type stubProbes struct {
	ambient       string
	ambientErr    error
	adcSA         string
	adcOK         bool
	account       string
	hasAccount    bool
	roles         map[string][]string
	tokenCreators []string
	works         bool
	// denyPolicy is whether a deny policy names the account. The zero value is
	// inverted deliberately: every stub describes the safe world unless it says
	// otherwise, and "no deny policy" is the finding.
	noDenyPolicy bool
	userKeys     []string
}

func (s stubProbes) install(t *testing.T) {
	t.Helper()
	origGet, origADC, origAcct := probeConfigGet, probeADCImpersonation, probeActiveAccount
	origRoles, origCreators, origWorks := probeMemberRoles, probeTokenCreators, probeImpersonationWorks
	origDenied, origKeys := probeDeniedPermissions, probeUserManagedKeys
	t.Cleanup(func() {
		probeConfigGet, probeADCImpersonation, probeActiveAccount = origGet, origADC, origAcct
		probeMemberRoles, probeTokenCreators, probeImpersonationWorks = origRoles, origCreators, origWorks
		probeDeniedPermissions, probeUserManagedKeys = origDenied, origKeys
	})

	account, hasAccount := s.account, s.hasAccount
	if account == "" {
		account, hasAccount = "gustav@example.com", true
	}

	probeConfigGet = func(string) (string, error) { return s.ambient, s.ambientErr }
	probeADCImpersonation = func() (string, bool, error) { return s.adcSA, s.adcOK, nil }
	probeActiveAccount = func() (string, bool, error) { return account, hasAccount, nil }
	probeMemberRoles = func(_, member string) ([]string, error) { return s.roles[member], nil }
	probeTokenCreators = func(string, string) ([]string, error) { return s.tokenCreators, nil }
	probeImpersonationWorks = func(string) (bool, string, error) { return s.works, "denied", nil }
	probeDeniedPermissions = func(string, string) ([]string, bool, error) {
		if s.noDenyPolicy {
			return nil, false, nil
		}
		return gcloud.ReadOnlyDeniedPermissions, true, nil
	}
	probeUserManagedKeys = func(string) ([]string, error) { return s.userKeys, nil }
}

const (
	roSA = "gcp-tui-ro@proj.iam.gserviceaccount.com"
	rwSA = "gcp-tui-rw@proj.iam.gserviceaccount.com"
)

// healthyConfig is one read-only identity bound to one environment: the setup
// the audit should find nothing wrong with.
func healthyConfig() *config.Config {
	return &config.Config{
		Identities: []config.Identity{
			{Name: "ro", ServiceAccount: roSA, ReadOnly: true},
			{Name: "rw", ServiceAccount: rwSA},
		},
		Envs: []config.Env{
			{Name: "staging", Project: "proj", Identity: "ro"},
		},
	}
}

func ids(checks []Check) []string {
	out := make([]string, len(checks))
	for i, c := range checks {
		out[i] = c.ID
	}
	return out
}

func has(checks []Check, id string) bool {
	for _, c := range checks {
		if c.ID == id {
			return true
		}
	}
	return false
}

func find(t *testing.T, checks []Check, id string) Check {
	t.Helper()
	for _, c := range checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("expected finding %q, got %v", id, ids(checks))
	return Check{}
}

func TestAudit_healthySetupReportsNothing(t *testing.T) {
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true, works: true}.install(t)

	if got := Audit(healthyConfig(), false); len(got) != 0 {
		t.Fatalf("expected a clean audit, got %v", ids(got))
	}
}

func TestAudit_operatorHoldingOwnerIsAnInfoNote(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{"user:gustav@example.com": {"roles/owner"}},
	}.install(t)

	c := find(t, Audit(healthyConfig(), true), "operator-holds-broad-access")
	if c.Severity != Info {
		t.Errorf("severity = %v, want Info — someone has to administer the project", c.Severity)
	}
	if !strings.Contains(c.Finding, "roles/owner") {
		t.Errorf("finding should name the role, got %q", c.Finding)
	}
}

func TestAudit_operatorWithoutBroadRolesIsNotFlagged(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{"user:gustav@example.com": {"roles/viewer"}},
	}.install(t)

	if got := Audit(healthyConfig(), true); has(got, "operator-holds-broad-access") {
		t.Errorf("a viewer operator was flagged as broad: %v", ids(got))
	}
}

func TestAudit_ambientImpersonationUnset(t *testing.T) {
	stubProbes{ambient: "", adcSA: roSA, adcOK: true}.install(t)

	got := Audit(healthyConfig(), false)

	c := find(t, got, "gcloud-impersonation-unset")
	if c.Severity != Warn {
		t.Errorf("severity = %v, want Warn", c.Severity)
	}
	// The fix must propose the read-only account, never the write one.
	if len(c.Fix) == 0 || c.Fix[len(c.Fix)-1] != roSA {
		t.Errorf("fix = %v, want it to end with %s", c.Fix, roSA)
	}
}

func TestAudit_ambientImpersonationPointsAtWriteIdentity(t *testing.T) {
	stubProbes{ambient: rwSA, adcSA: roSA, adcOK: true}.install(t)

	got := Audit(healthyConfig(), false)

	if !has(got, "gcloud-impersonation-writable") {
		t.Fatalf("expected gcloud-impersonation-writable, got %v", ids(got))
	}
	// It is set, so the "unset" check must not also fire.
	if has(got, "gcloud-impersonation-unset") {
		t.Errorf("unset check fired while a value was set: %v", ids(got))
	}
}

func TestAudit_adcNotImpersonated(t *testing.T) {
	stubProbes{ambient: roSA, adcOK: false}.install(t)

	c := find(t, Audit(healthyConfig(), false), "adc-not-impersonated")
	if !strings.Contains(c.Detail, "Terraform") {
		t.Errorf("detail should explain what ADC reaches, got %q", c.Detail)
	}
}

func TestAudit_envWithoutIdentity(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs = append(cfg.Envs, config.Env{Name: "retooldb", Project: "proj"})
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true}.install(t)

	c := find(t, Audit(cfg, false), "env-without-identity")
	if c.Env != "retooldb" {
		t.Errorf("env = %q, want retooldb", c.Env)
	}
}

// A default_identity covers environments that bind nothing, so the check must
// not fire on its own absence of a per-env binding.
func TestAudit_defaultIdentityCoversUnboundEnv(t *testing.T) {
	cfg := healthyConfig()
	cfg.DefaultIdentity = "ro"
	cfg.Envs = append(cfg.Envs, config.Env{Name: "retooldb", Project: "proj"})
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true}.install(t)

	if got := Audit(cfg, false); has(got, "env-without-identity") {
		t.Errorf("default_identity should cover the unbound env, got %v", ids(got))
	}
}

// With no identities declared at all, impersonation is simply not this setup's
// model — the audit must stay silent rather than nag about a scheme the
// operator never opted into.
func TestAudit_noIdentitiesDeclaredStaysQuiet(t *testing.T) {
	cfg := &config.Config{Envs: []config.Env{{Name: "staging", Project: "proj"}}}
	stubProbes{}.install(t)

	if got := Audit(cfg, false); len(got) != 0 {
		t.Errorf("expected no findings without identities, got %v", ids(got))
	}
}

func TestAudit_writeIdentityBoundToProtectedEnv(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs = append(cfg.Envs, config.Env{Name: "production", Project: "proj", Identity: "rw", Confirm: true})
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true}.install(t)

	got := Audit(cfg, false)
	if !has(got, "write-identity-bound") {
		t.Errorf("expected write-identity-bound, got %v", ids(got))
	}
	if !has(got, "protected-env-write-default") {
		t.Errorf("expected protected-env-write-default, got %v", ids(got))
	}
}

func TestAudit_crossProjectIdentity(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs[0].Project = "other-project"
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true}.install(t)

	c := find(t, Audit(cfg, false), "identity-cross-project")
	if c.Severity != Info {
		t.Errorf("cross-project is legitimate when granted; want Info, got %v", c.Severity)
	}
}

func TestAudit_deepChecksSkippedWhenShallow(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{"serviceAccount:" + roSA: {"roles/owner"}},
	}.install(t)

	if got := Audit(healthyConfig(), false); has(got, "readonly-identity-has-write-roles") {
		t.Errorf("deep check ran without --deep: %v", ids(got))
	}
}

func TestAudit_readonlyIdentityHoldingWriteRoles(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{
			"serviceAccount:" + roSA: {"roles/viewer", "roles/cloudsql.admin", "projects/proj/roles/gcpTuiWriter"},
		},
	}.install(t)

	c := find(t, Audit(healthyConfig(), true), "readonly-identity-has-write-roles")
	if !strings.Contains(c.Finding, "roles/cloudsql.admin") {
		t.Errorf("finding should name the admin role, got %q", c.Finding)
	}
	if !strings.Contains(c.Finding, "gcpTuiWriter") {
		t.Errorf("finding should name the custom role, got %q", c.Finding)
	}
	if !c.Deep {
		t.Error("check should be marked Deep")
	}
}

func TestAudit_readonlyIdentityWithOnlyReadRolesIsClean(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{
			"serviceAccount:" + roSA: {"roles/cloudsql.viewer", "roles/logging.viewer", "roles/secretmanager.secretAccessor", "roles/browser", "roles/cloudsql.client", "roles/cloudsql.instanceUser"},
		},
	}.install(t)

	if got := Audit(healthyConfig(), true); has(got, "readonly-identity-has-write-roles") {
		t.Errorf("read roles flagged as write: %v", ids(got))
	}
}

// The roles the old denylist let through. Each one grants a write that the
// readonly flag claims is impossible, and none of them ends in Admin.
func TestAudit_readonlyIdentityHoldingUnobviousWriteRoles(t *testing.T) {
	for _, role := range []string{
		"roles/cloudsql.editor",
		"roles/secretmanager.secretVersionAdder",
		"roles/storage.objectCreator",
	} {
		t.Run(role, func(t *testing.T) {
			stubProbes{
				ambient: roSA, adcSA: roSA, adcOK: true, works: true,
				roles: map[string][]string{"serviceAccount:" + roSA: {"roles/cloudsql.viewer", role}},
			}.install(t)

			c := find(t, Audit(healthyConfig(), true), "readonly-identity-has-write-roles")
			if !strings.Contains(c.Finding, role) {
				t.Errorf("finding should name %s, got %q", role, c.Finding)
			}
			if strings.Contains(c.Finding, "roles/cloudsql.viewer") {
				t.Errorf("viewer role should not be reported as a write role: %q", c.Finding)
			}
		})
	}
}

// An unrecognised role fails closed: the audit cannot judge what it does not
// know, and reporting is the safe direction.
func TestAudit_unknownRoleOnReadonlyIdentityIsReported(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{"serviceAccount:" + roSA: {"roles/run.invoker"}},
	}.install(t)

	c := find(t, Audit(healthyConfig(), true), "readonly-identity-has-write-roles")
	if !strings.Contains(c.Finding, "roles/run.invoker") {
		t.Errorf("unknown role should be reported, got %q", c.Finding)
	}
}

// The operator check keeps its own, narrower notion of "broad": an operator
// holding roles/logging.logWriter is not a finding, holding owner is.
func TestAudit_operatorNarrowWriteRolesAreNotBroad(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{
			"user:gustav@example.com": {"roles/logging.logWriter", "roles/iam.serviceAccountTokenCreator"},
		},
	}.install(t)

	if got := Audit(healthyConfig(), true); has(got, "operator-holds-broad-access") {
		t.Errorf("narrow operator roles reported as broad: %v", ids(got))
	}
}

// Project-wide secret access only matters on a protected environment — that is
// the one where "can read every credential" is the finding worth interrupting for.
func TestAudit_projectWideSecretAccessOnProtectedEnv(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs[0].Confirm = true
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{
			"serviceAccount:" + roSA: {"roles/viewer", "roles/secretmanager.secretAccessor"},
		},
	}.install(t)

	if !has(Audit(cfg, true), "protected-env-project-wide-secret-access") {
		t.Error("expected the stale-secret-grant finding on a protected env")
	}
	if has(Audit(healthyConfig(), true), "protected-env-project-wide-secret-access") {
		t.Error("unprotected env should not raise it")
	}
}

func TestAudit_impersonationBrokenSkipsRoleChecks(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: false,
		roles: map[string][]string{"serviceAccount:" + roSA: {"roles/owner"}},
	}.install(t)

	got := Audit(healthyConfig(), true)
	if !has(got, "identity-not-impersonable") {
		t.Fatalf("expected identity-not-impersonable, got %v", ids(got))
	}
	// Reporting "it holds too much" about an account you cannot use is noise
	// stacked on the finding that actually matters.
	if has(got, "readonly-identity-has-write-roles") {
		t.Errorf("role findings piled onto a broken identity: %v", ids(got))
	}
}

func TestAudit_ignoreListSuppresses(t *testing.T) {
	cfg := healthyConfig()
	cfg.Doctor.Ignore = []string{"gcloud-impersonation-unset", "operator-is-admin"}
	stubProbes{ambient: "", adcSA: roSA, adcOK: true}.install(t)

	if got := Audit(cfg, false); len(got) != 0 {
		t.Errorf("ignored findings still reported: %v", ids(got))
	}
}

// A probe that fails must cost only its own checks. An audit that reports
// nothing because one lookup errored is worse than a partial one.
func TestAudit_failedProbeDropsOnlyItsOwnChecks(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs = append(cfg.Envs, config.Env{Name: "retooldb", Project: "proj"})
	stubProbes{ambientErr: errors.New("gcloud exploded"), adcSA: roSA, adcOK: true}.install(t)

	got := Audit(cfg, false)
	if has(got, "gcloud-impersonation-unset") {
		t.Errorf("reported a finding from a failed probe: %v", ids(got))
	}
	if !has(got, "env-without-identity") {
		t.Errorf("unrelated check dropped after a probe error: %v", ids(got))
	}
}

// An identity used by two environments in the same project is probed once —
// deep checks cost API calls per use, and duplicate findings read as two
// separate problems.
func TestAudit_identityUsedTwiceIsProbedOnce(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs = append(cfg.Envs, config.Env{Name: "retooldb", Project: "proj", Identity: "ro"})

	calls := 0
	stubProbes{ambient: roSA, adcSA: roSA, adcOK: true, works: true}.install(t)
	probeImpersonationWorks = func(string) (bool, string, error) { calls++; return true, "", nil }

	Audit(cfg, true)
	if calls != 1 {
		t.Errorf("impersonation probed %d times, want 1", calls)
	}
}

func TestSuggestedAmbient_prefersTheMostUsedReadOnlyAccount(t *testing.T) {
	cfg := &config.Config{
		Identities: []config.Identity{
			{Name: "a-ro", ServiceAccount: "a@p.iam.gserviceaccount.com", ReadOnly: true},
			{Name: "b-ro", ServiceAccount: "b@p.iam.gserviceaccount.com", ReadOnly: true},
		},
		Envs: []config.Env{
			{Name: "one", Identity: "b-ro"},
			{Name: "two", Identity: "b-ro"},
			{Name: "three", Identity: "a-ro"},
		},
	}
	if got := suggestedAmbient(cfg); got != "b@p.iam.gserviceaccount.com" {
		t.Errorf("suggestedAmbient = %q, want the account two envs use", got)
	}
}

func TestSuggestedAmbient_neverSuggestsAWriteIdentity(t *testing.T) {
	cfg := &config.Config{
		Identities: []config.Identity{{Name: "rw", ServiceAccount: rwSA}},
		Envs:       []config.Env{{Name: "one", Identity: "rw"}},
	}
	if got := suggestedAmbient(cfg); got != "" {
		t.Errorf("suggestedAmbient = %q, want empty rather than a write account", got)
	}
}

func TestAudit_denyPolicyAbsent(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true, noDenyPolicy: true,
		roles: map[string][]string{"serviceAccount:" + roSA: {"roles/cloudsql.viewer"}},
	}.install(t)

	c := find(t, Audit(healthyConfig(), true), "deny-policy-absent")
	if !c.Deep {
		t.Error("check should be marked Deep")
	}
	if !strings.Contains(c.Detail, "allow-side") {
		t.Errorf("detail should say why an allow-only posture is the problem, got %q", c.Detail)
	}
}

// A deny policy is only meaningful on an identity that claims to be read-only;
// a write identity is supposed to be able to write.
func TestAudit_denyPolicyNotRequiredOnWriteIdentity(t *testing.T) {
	cfg := healthyConfig()
	cfg.Envs[0].Identity = "rw"
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true, noDenyPolicy: true,
		roles: map[string][]string{"serviceAccount:" + rwSA: {"roles/cloudsql.admin"}},
	}.install(t)

	if got := Audit(cfg, true); has(got, "deny-policy-absent") {
		t.Errorf("write identity should not need a deny policy: %v", ids(got))
	}
}

func TestAudit_userManagedKeysOnReadonlyIdentity(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		userKeys: []string{"abc123"},
		roles:    map[string][]string{"serviceAccount:" + roSA: {"roles/cloudsql.viewer"}},
	}.install(t)

	c := find(t, Audit(healthyConfig(), true), "readonly-identity-has-user-keys")
	if !strings.Contains(c.Finding, "1 user-managed key") {
		t.Errorf("finding should count the keys, got %q", c.Finding)
	}
	if !strings.Contains(c.Detail, "disableServiceAccountKeyCreation") {
		t.Errorf("detail should name the org policy, got %q", c.Detail)
	}
}

func TestAudit_noUserManagedKeysIsQuiet(t *testing.T) {
	stubProbes{
		ambient: roSA, adcSA: roSA, adcOK: true, works: true,
		roles: map[string][]string{"serviceAccount:" + roSA: {"roles/cloudsql.viewer"}},
	}.install(t)

	if got := Audit(healthyConfig(), true); has(got, "readonly-identity-has-user-keys") {
		t.Errorf("no keys should raise nothing: %v", ids(got))
	}
}
