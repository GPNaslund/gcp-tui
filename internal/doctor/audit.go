package doctor

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/gcloud"
)

// Severity separates the two things a posture finding can be. Neither ever
// blocks a command: Inspect/Ensure answer "can this machine talk to GCP", and
// those failures are the ones that stop work. An audit finding says the setup
// still works but has drifted from safe, which is advice, not an obstacle. A
// tool that refuses to run because your IAM is imperfect gets uninstalled.
type Severity int

const (
	// Info is a judgement call — true, worth knowing, not necessarily wrong.
	Info Severity = iota
	// Warn is a gap that meaningfully widens what a mistake can reach.
	Warn
)

func (s Severity) String() string {
	if s == Warn {
		return "warn"
	}
	return "info"
}

// Check is one posture finding. Only failing checks are returned by Audit, so
// OK exists for the caller that wants to render a full pass/fail list rather
// than for filtering.
type Check struct {
	ID       string   `json:"id"` // stable across runs; what config's ignore list names
	Severity Severity `json:"-"`
	Level    string   `json:"severity"`
	OK       bool     `json:"ok"`
	Finding  string   `json:"finding"`        // one line, states what is true
	Detail   string   `json:"detail"`         // why it matters
	Fix      []string `json:"fix,omitempty"`  // argv that resolves it, nil if not automatable
	Env      string   `json:"env,omitempty"`  // environment the finding concerns
	Deep     bool     `json:"deep,omitempty"` // required an API call
}

// Probes are the outside-world lookups the audit makes. They are package vars
// so tests can inject state instead of standing up a GCP project — the same
// seam gate_test.go uses for confirmFn.
var (
	probeConfigGet          = gcloud.ConfigGet
	probeADCImpersonation   = gcloud.ADCImpersonation
	probeActiveAccount      = gcloud.ActiveAccount
	probeMemberRoles        = gcloud.MemberRoles
	probeTokenCreators      = gcloud.TokenCreators
	probeImpersonationWorks = gcloud.ImpersonationWorks
	probeDeniedPermissions  = gcloud.DeniedPermissions
	probeUserManagedKeys    = gcloud.UserManagedKeys
)

// gcloudImpersonationProperty is the config property that makes every gcloud
// invocation by this user impersonate, including ones this tool never sees.
const gcloudImpersonationProperty = "auth/impersonate_service_account"

// Audit reports where the safety setup has drifted. It changes nothing and
// prompts for nothing.
//
// deep enables the checks that cost API calls (one or more per identity), so
// the cheap local checks stay usable from anywhere without a latency budget.
// Errors from individual probes are not fatal: an audit that reports nothing
// because one lookup failed is worse than a partial one, so a failed probe
// simply omits its checks.
func Audit(cfg *config.Config, deep bool) []Check {
	var checks []Check
	add := func(c Check) {
		if c.OK || cfg.Doctor.Ignored(c.ID) {
			return
		}
		c.Level = c.Severity.String()
		checks = append(checks, c)
	}

	readonlySAs := readonlyServiceAccounts(cfg)

	auditAmbient(cfg, readonlySAs, add)
	auditConfig(cfg, add)
	if deep {
		auditGCP(cfg, add)
	}
	return checks
}

// auditAmbient covers state outside this tool: what a bare `gcloud` in any
// terminal — or in an agent's own process — runs as.
func auditAmbient(cfg *config.Config, readonlySAs map[string]bool, add func(Check)) {
	if len(cfg.Identities) == 0 {
		return // nothing declared: impersonation is not this setup's model
	}

	ambient, err := probeConfigGet(gcloudImpersonationProperty)
	if err == nil {
		suggested := suggestedAmbient(cfg)
		add(Check{
			ID:       "gcloud-impersonation-unset",
			Severity: Warn,
			OK:       ambient != "",
			Finding:  "gcloud itself is not impersonating; a bare `gcloud` command runs as you",
			Detail: "This tool's identity only applies to calls it makes. Anything run outside it — " +
				"including an agent's own shell — uses your account and its full access.",
			Fix: fixSetAmbient(suggested),
		})
		if ambient != "" && !readonlySAs[ambient] {
			add(Check{
				ID:       "gcloud-impersonation-writable",
				Severity: Warn,
				Finding:  "gcloud's ambient identity (" + ambient + ") is not a read-only one",
				Detail: "Every stray gcloud command inherits write access. The ambient default is " +
					"the one you never consciously choose, so it should be the harmless one.",
				Fix: fixSetAmbient(suggestedAmbient(cfg)),
			})
		}
	}

	adcSA, impersonated, err := probeADCImpersonation()
	if err == nil {
		add(Check{
			ID:       "adc-not-impersonated",
			Severity: Warn,
			OK:       impersonated,
			Finding:  "Application Default Credentials are not impersonated",
			Detail: "ADC is what client libraries, Terraform and cloud-sql-proxy authenticate with. " +
				"The gcloud impersonation setting does not reach them, so they still act as you.",
			Fix: fixLoginADC(suggestedAmbient(cfg)),
		})
		if impersonated && !readonlySAs[adcSA] {
			add(Check{
				ID:       "adc-impersonation-writable",
				Severity: Warn,
				Finding:  "ADC impersonates " + adcSA + ", which is not a read-only identity",
				Detail:   "Anything authenticating through ADC can write, without ever passing a flag.",
				Fix:      fixLoginADC(suggestedAmbient(cfg)),
			})
		}
	}

}

// auditConfig covers coherence within config.toml alone. These are the cheapest
// checks and include the highest-value one: an environment nobody bound an
// identity to runs as the operator, which is how a newly added environment
// silently escapes the whole scheme.
func auditConfig(cfg *config.Config, add func(Check)) {
	if len(cfg.Identities) == 0 {
		return
	}
	for i := range cfg.Envs {
		env := &cfg.Envs[i]
		if env.Identity == "" && cfg.DefaultIdentity == "" {
			add(Check{
				ID:       "env-without-identity",
				Severity: Warn,
				Env:      env.Name,
				Finding:  "environment " + env.Name + " binds no identity, so it runs as you",
				Detail: "Other environments here do impersonate. This one was probably added after " +
					"the identities were set up.",
				Fix: []string{"gcp-tui", "identity", "show", env.Name},
			})
			continue
		}

		id, ok := cfg.FindIdentity(effectiveIdentityName(cfg, env))
		if !ok {
			continue // Resolve reports unknown names as errors; not the audit's job
		}

		if saProject := gcloud.ProjectFromServiceAccount(id.ServiceAccount); saProject != "" && saProject != env.Project {
			add(Check{
				ID:       "identity-cross-project",
				Severity: Info,
				Env:      env.Name,
				Finding:  "environment " + env.Name + " (project " + env.Project + ") uses an identity from " + saProject,
				Detail: "Legitimate if that account was granted roles in " + env.Project + " — cross-project " +
					"impersonation works. Worth confirming, because impersonation succeeds either way " +
					"and every call fails with 403 when the grant is missing. `doctor --deep` checks the " +
					"roles it actually holds.",
			})
		}

		if !id.ReadOnly {
			add(Check{
				ID:       "write-identity-bound",
				Severity: Warn,
				Env:      env.Name,
				Finding:  "environment " + env.Name + " defaults to write identity " + id.Name,
				Detail: "Writes there need no deliberate act. Binding the read-only identity and passing " +
					"--identity " + id.Name + " for the rare write keeps the default harmless.",
			})
			if env.Confirm {
				add(Check{
					ID:       "protected-env-write-default",
					Severity: Warn,
					Env:      env.Name,
					Finding:  "environment " + env.Name + " is marked protected but defaults to a write identity",
					Detail: "confirm = true says this environment deserves a typed confirmation; the identity " +
						"binding says its default posture is write. One of the two is not what you meant.",
				})
			}
		}
	}
}

// auditGCP covers what GCP says, rather than what the config claims. Every check
// here costs at least one API call.
func auditGCP(cfg *config.Config, add func(Check)) {
	uses := identityUses(cfg)
	auditOperatorAccess(uses, add)

	// An identity can be bound to several environments; probe each account once
	// per project it is actually used in.
	for _, use := range uses {
		id := use.identity

		if works, why, err := probeImpersonationWorks(id.ServiceAccount); err == nil {
			add(Check{
				ID:       "identity-not-impersonable",
				Severity: Warn,
				Deep:     true,
				OK:       works,
				Env:      use.env,
				Finding:  "cannot impersonate " + id.ServiceAccount,
				Detail: "Commands for " + use.env + " will fail. Usually a missing " +
					"roles/iam.serviceAccountTokenCreator binding on the service account itself, " +
					"or a grant made in the last minute that has not propagated. (" + why + ")",
				Fix: []string{"gcp-tui", "identity", "show", use.env, "--check"},
			})
			if !works {
				continue // role lookups below would only add noise
			}
		}

		roles, err := probeMemberRoles(use.project, "serviceAccount:"+id.ServiceAccount)
		if err != nil {
			// A probe that fails takes its checks with it, so it has to say so.
			// Staying silent here reports a project as clean when the truth is
			// that nothing about it could be read — the one failure mode a
			// safety audit must not have.
			add(Check{
				ID:       "audit-incomplete",
				Severity: Warn,
				Deep:     true,
				Env:      use.env,
				Finding:  "could not read the IAM policy of " + use.project + ", so its identities went unchecked",
				Detail: "Everything below about " + use.env + " is missing rather than clean. Usually the " +
					"audit itself lacks permission on that project. (" + err.Error() + ")",
			})
			continue
		}

		if id.ReadOnly {
			if wide := writeRoles(roles); len(wide) > 0 {
				add(Check{
					ID:       "readonly-identity-has-write-roles",
					Severity: Warn,
					Deep:     true,
					Env:      use.env,
					Finding:  id.Name + " is declared read-only but holds " + strings.Join(wide, ", "),
					Detail: "The readonly flag is this tool's own gate and binds only the code paths we " +
						"wrote. GCP will allow these. Whatever else reaches this account — an agent's " +
						"raw gcloud, a script — is bounded by the roles, not by the flag.",
				})
			}
		}

		if id.ReadOnly {
			if _, found, err := probeDeniedPermissions(use.project, id.ServiceAccount); err == nil {
				add(Check{
					ID:       "deny-policy-absent",
					Severity: Warn,
					Deep:     true,
					OK:       found,
					Env:      use.env,
					Finding:  "no IAM deny policy in " + use.project + " names " + id.Name,
					Detail: "Every other control here is allow-side, and an allow-side posture degrades " +
						"silently: the roles are right today and one binding added next month widens " +
						"them with nothing to notice. A deny policy beats every allow, including " +
						"roles/owner, so it is the only control that still holds after that. " +
						"`gcp-tui identity setup` offers to create one; for an existing identity, " +
						"`gcloud iam policies create` with an attachment point of " +
						gcloud.DenyPolicyAttachmentPoint(use.project) + " is the command.",
				})
			}

			if keys, err := probeUserManagedKeys(id.ServiceAccount); err == nil && len(keys) > 0 {
				add(Check{
					ID:       "readonly-identity-has-user-keys",
					Severity: Warn,
					Deep:     true,
					Env:      use.env,
					Finding:  fmt.Sprintf("%s has %d user-managed key(s)", id.Name, len(keys)),
					Detail: "A downloaded JSON key is a permanent credential. It works with no gcloud " +
						"config, no impersonation grant and no expiry, so one key defeats the " +
						"short-lived-token argument this whole model rests on — and nothing in the " +
						"audit can tell you where a copy of it now lives. " +
						"constraints/iam.disableServiceAccountKeyCreation is the org policy that stops " +
						"the next one; this tool does not set org policy.",
					Fix: []string{"gcloud", "iam", "service-accounts", "keys", "list",
						"--iam-account=" + id.ServiceAccount, "--managed-by=user"},
				})
			}
		}

		if use.confirm && hasRole(roles, "roles/secretmanager.secretAccessor") {
			add(Check{
				ID:       "protected-env-project-wide-secret-access",
				Severity: Warn,
				Deep:     true,
				Env:      use.env,
				Finding:  id.Name + " can read every secret in " + use.project,
				Detail: "Granted at project level on a protected environment. This is the binding that gets " +
					"added for one migration and stays forever. Per-secret grants do not appear here, so " +
					"narrowing it makes this finding go away. I cannot tell how long it has been in place.",
			})
		}

		if !id.ReadOnly && use.confirm {
			if creators, err := probeTokenCreators(use.project, id.ServiceAccount); err == nil && len(creators) > 0 {
				add(Check{
					ID:       "protected-env-write-impersonators",
					Severity: Info,
					Deep:     true,
					Env:      use.env,
					Finding:  fmt.Sprintf("%d member(s) can impersonate write identity %s: %s", len(creators), id.Name, strings.Join(creators, ", ")),
					Detail: "Not wrong — someone has to be able to. Worth re-justifying periodically, since " +
						"this is the list that only ever grows.",
				})
			}
		}
	}
}

// auditOperatorAccess reports what the logged-in human can do directly. This is
// the check that keeps the rest honest: every ambient impersonation setting is a
// default that anything can unset, so the operator's own roles are the real
// ceiling on what a mistake — or an agent with a shell — can reach.
//
// It is Info, never Warn. Someone has to be able to administer these projects,
// and a finding you cannot act on today should not look like a defect.
func auditOperatorAccess(uses []identityUse, add func(Check)) {
	account, ok, err := probeActiveAccount()
	if err != nil || !ok {
		return
	}
	seen := map[string]bool{}
	for _, use := range uses {
		if seen[use.project] {
			continue
		}
		seen[use.project] = true

		roles, err := probeMemberRoles(use.project, "user:"+account)
		if err != nil {
			continue // auditGCP reports the unreadable project once, as audit-incomplete
		}
		wide := broadRoles(roles)
		if len(wide) == 0 {
			continue
		}
		add(Check{
			ID:       "operator-holds-broad-access",
			Severity: Info,
			Deep:     true,
			Env:      use.env,
			Finding:  account + " holds " + strings.Join(wide, ", ") + " on " + use.project,
			Detail: "Impersonation lowers what you use day to day; it does not lower what you have. " +
				"Anything running as you can unset the ambient identity and fall back to this. " +
				"A separate gcloud configuration for admin work, activated deliberately, is the " +
				"version of this that actually holds.",
		})
	}
}

// identityUse is one (identity, environment) pairing, carrying the environment
// facts the GCP-side checks need.
type identityUse struct {
	identity *config.Identity
	env      string
	project  string
	confirm  bool
}

func identityUses(cfg *config.Config) []identityUse {
	var uses []identityUse
	seen := map[string]bool{}
	for i := range cfg.Envs {
		env := &cfg.Envs[i]
		name := effectiveIdentityName(cfg, env)
		if name == "" {
			continue
		}
		id, ok := cfg.FindIdentity(name)
		if !ok {
			continue
		}
		key := id.ServiceAccount + "\x00" + env.Project
		if seen[key] {
			continue
		}
		seen[key] = true
		uses = append(uses, identityUse{identity: id, env: env.Name, project: env.Project, confirm: env.Confirm})
	}
	return uses
}

func effectiveIdentityName(cfg *config.Config, env *config.Env) string {
	if env.Identity != "" {
		return env.Identity
	}
	return cfg.DefaultIdentity
}

func readonlyServiceAccounts(cfg *config.Config) map[string]bool {
	m := make(map[string]bool, len(cfg.Identities))
	for _, id := range cfg.Identities {
		if id.ReadOnly {
			m[id.ServiceAccount] = true
		}
	}
	return m
}

// suggestedAmbient picks the service account to propose as the ambient default:
// a read-only one, preferring whatever the most environments already use, so the
// suggestion matches the setup rather than an arbitrary first entry.
func suggestedAmbient(cfg *config.Config) string {
	counts := map[string]int{}
	for i := range cfg.Envs {
		name := effectiveIdentityName(cfg, &cfg.Envs[i])
		if id, ok := cfg.FindIdentity(name); ok && id.ReadOnly {
			counts[id.ServiceAccount]++
		}
	}
	best, bestN := "", 0
	for sa, n := range counts {
		// Ties break on the account name so the suggestion is stable run to run.
		if n > bestN || (n == bestN && sa < best) {
			best, bestN = sa, n
		}
	}
	if best != "" {
		return best
	}
	var readonly []string
	for _, id := range cfg.Identities {
		if id.ReadOnly {
			readonly = append(readonly, id.ServiceAccount)
		}
	}
	sort.Strings(readonly)
	if len(readonly) > 0 {
		return readonly[0]
	}
	return ""
}

func fixSetAmbient(sa string) []string {
	if sa == "" {
		return nil
	}
	return []string{"gcloud", "config", "set", gcloudImpersonationProperty, sa}
}

func fixLoginADC(sa string) []string {
	if sa == "" {
		return nil
	}
	return []string{"gcloud", "auth", "application-default", "login", "--impersonate-service-account=" + sa}
}

// readOnlyRolePatterns are the suffixes that make a predefined role readable
// but not writable. GCP's naming is consistent enough for these three to carry
// the allowlist: a role ending .viewer, .reader or .get grants no mutation.
var readOnlyRolePatterns = []string{".viewer", ".reader", ".get"}

// readOnlyRoleExceptions are the read-only roles whose names do not follow the
// pattern. Kept deliberately short: every entry here is a role someone decided
// is safe, and that decision is only as good as the reading behind it.
var readOnlyRoleExceptions = map[string]bool{
	"roles/viewer":                       true,
	"roles/browser":                      true,
	"roles/secretmanager.secretAccessor": true, // reads values; project-wide use has its own check
	"roles/iam.securityReviewer":         true,
	// These two only open the door to a database. What the account may do inside is
	// decided by its database role, which IAM cannot show and this audit does not check.
	"roles/cloudsql.client":                 true,
	"roles/cloudsql.instanceUser":           true,
	"roles/serviceusage.serviceUsageViewer": true,
}

// writeRoles returns the roles a read-only identity should not hold.
//
// It is an allowlist, not a denylist, and that inversion is the point: a
// denylist of *.admin and owner/editor passes roles/cloudsql.editor and
// roles/secretmanager.secretVersionAdder, which is exactly the drift
// readonly-identity-has-write-roles exists to catch. An
// unrecognised role — including every custom role, whose permissions cannot be
// judged from its name — is reported, so this fails closed the way gate.Decide
// does with its zero value.
func writeRoles(roles []string) []string {
	var out []string
	for _, r := range roles {
		if isReadOnlyRole(r) {
			continue
		}
		if strings.HasPrefix(r, "projects/") || strings.HasPrefix(r, "organizations/") {
			out = append(out, r+" (custom)")
			continue
		}
		out = append(out, r)
	}
	return out
}

// broadRoles returns the roles that make a *human* account a wide blast radius.
// It stays a denylist on purpose, and is not writeRoles: the operator is
// supposed to hold write roles — someone has to administer the project — so
// listing every non-viewer role they hold would turn operator-holds-broad-access
// into noise. Owner, editor, admin and custom roles are the ones worth naming.
func broadRoles(roles []string) []string {
	var out []string
	for _, r := range roles {
		switch {
		case r == "roles/owner", r == "roles/editor":
			out = append(out, r)
		case strings.HasPrefix(r, "projects/"), strings.HasPrefix(r, "organizations/"):
			out = append(out, r+" (custom)")
		case strings.HasSuffix(r, "Admin"), strings.HasSuffix(r, ".admin"):
			out = append(out, r)
		}
	}
	return out
}

func isReadOnlyRole(role string) bool {
	if readOnlyRoleExceptions[role] {
		return true
	}
	if !strings.HasPrefix(role, "roles/") {
		return false // custom roles are never judged by name
	}
	for _, suffix := range readOnlyRolePatterns {
		if strings.HasSuffix(role, suffix) {
			return true
		}
	}
	return false
}

func hasRole(roles []string, want string) bool {
	for _, r := range roles {
		if r == want {
			return true
		}
	}
	return false
}
