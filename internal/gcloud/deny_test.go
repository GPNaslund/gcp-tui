package gcloud

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

// The attachment point is passed to gcloud with plain slashes: gcloud encodes
// them itself (lib/surface/iam/policies/create.py), so pre-encoding here would
// produce %252F in the resource name.
func TestDenyPolicyAttachmentPoint_isNotPreEncoded(t *testing.T) {
	got := DenyPolicyAttachmentPoint("my-project")
	if want := "cloudresourcemanager.googleapis.com/projects/my-project"; got != want {
		t.Errorf("attachment point = %q; want %q", got, want)
	}
	if strings.Contains(got, "%2F") {
		t.Errorf("attachment point must not be URL-encoded: %q", got)
	}
}

// Deny rules name principals in the principal:// form, not the
// "serviceAccount:" form used by allow bindings — a policy written with the
// wrong one is accepted and denies nobody.
func TestDenyPrincipal_usesThePrincipalURI(t *testing.T) {
	got := DenyPrincipal("ro@proj.iam.gserviceaccount.com")
	want := "principal://iam.googleapis.com/projects/-/serviceAccounts/ro@proj.iam.gserviceaccount.com"
	if got != want {
		t.Errorf("principal = %q; want %q", got, want)
	}
}

func TestDenyPolicyFile_shape(t *testing.T) {
	doc, err := DenyPolicyFile("ro@proj.iam.gserviceaccount.com", ReadOnlyDeniedPermissions)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Rules []struct {
			DenyRule struct {
				DeniedPrincipals  []string `json:"deniedPrincipals"`
				DeniedPermissions []string `json:"deniedPermissions"`
			} `json:"denyRule"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(doc, &parsed); err != nil {
		t.Fatalf("policy document is not valid JSON: %v", err)
	}
	if len(parsed.Rules) != 1 {
		t.Fatalf("want 1 rule, got %d", len(parsed.Rules))
	}
	rule := parsed.Rules[0].DenyRule
	if len(rule.DeniedPrincipals) != 1 || !strings.HasPrefix(rule.DeniedPrincipals[0], "principal://") {
		t.Errorf("denied principals wrong: %v", rule.DeniedPrincipals)
	}
	if len(rule.DeniedPermissions) != len(ReadOnlyDeniedPermissions) {
		t.Errorf("denied permissions = %v", rule.DeniedPermissions)
	}
	for _, perm := range rule.DeniedPermissions {
		if !strings.Contains(perm, ".googleapis.com/") {
			t.Errorf("permission %q is not in {service_fqdn}/{resource}.{verb} form", perm)
		}
	}
}

func TestDenyPolicyID_isDerivedFromTheAccount(t *testing.T) {
	if got := DenyPolicyID("gcp-tui-readonly@proj.iam.gserviceaccount.com"); got != "gcp-tui-deny-gcp-tui-readonly" {
		t.Errorf("policy id = %q", got)
	}
}

func TestPolicyIDFromName(t *testing.T) {
	name := "policies/cloudresourcemanager.googleapis.com%2Fprojects%2F123/denypolicies/gcp-tui-deny-ro"
	if got := policyIDFromName(name); got != "gcp-tui-deny-ro" {
		t.Errorf("id = %q", got)
	}
}

// captureDryRun runs fn with run.DryRun set and returns the command lines it
// would have executed.
func captureDryRun(t *testing.T, fn func()) string {
	t.Helper()
	orig := run.DryRunOut
	var buf bytes.Buffer
	run.DryRunOut, run.DryRun = &buf, true
	t.Cleanup(func() { run.DryRunOut, run.DryRun = orig, false })

	fn()
	return buf.String()
}

// The whole deny-policy feature is one gcloud invocation, so its argv is the
// thing worth pinning: a wrong flag name here fails only against a real
// project, which is the one place this is expensive to discover.
func TestCreateDenyPolicy_commandLine(t *testing.T) {
	got := captureDryRun(t, func() {
		_ = CreateDenyPolicy("my-project", "ro@my-project.iam.gserviceaccount.com", ReadOnlyDeniedPermissions)
	})
	for _, want := range []string{
		"gcloud iam policies create gcp-tui-deny-ro",
		"--attachment-point=cloudresourcemanager.googleapis.com/projects/my-project",
		"--kind=denypolicies",
		"--policy-file=",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("command line should contain %q, got:\n%s", want, got)
		}
	}
}

// Both halves of the agent gcloud home have to name the same directory, and
// the ADC login has to carry the impersonation flag — without it the login
// writes the operator's own credential into the agent's home, which looks like
// success and is the exact opposite of the intent.
func TestSetupAgentHome_commandLines(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gcloud-agent")
	got := captureDryRun(t, func() {
		_ = SetupAgentHome(dir, "my-project", "ro@my-project.iam.gserviceaccount.com")
	})
	for _, want := range []string{
		"CLOUDSDK_CONFIG=" + dir + " gcloud config set project my-project",
		"CLOUDSDK_CONFIG=" + dir + " gcloud config set auth/impersonate_service_account ro@my-project.iam.gserviceaccount.com",
		"CLOUDSDK_CONFIG=" + dir + " gcloud auth application-default login --impersonate-service-account=ro@my-project.iam.gserviceaccount.com",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("command line should contain %q, got:\n%s", want, got)
		}
	}
}
