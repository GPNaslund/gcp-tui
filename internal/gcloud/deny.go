package gcloud

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

// Everything gcp-tui grants is allow-side, and an allow-side posture degrades
// silently: the roles are right the day they are granted and one binding added
// next month widens them with nothing to notice. An IAM deny policy is the one
// control that survives that — a deny beats every allow, including roles/owner,
// so it holds even when the role list drifts.
//
// The shapes here are checked against the gcloud SDK's own source rather than
// guessed: the attachment point is passed with plain slashes and gcloud
// URL-encodes it itself (lib/surface/iam/policies/create.py), and the policy
// file schema is GoogleIamV2Policy / GoogleIamV2PolicyRule / GoogleIamV2DenyRule
// (lib/googlecloudsdk/generated_clients/apis/iam/v2/iam_v2_messages.py).

// ReadOnlyDeniedPermissions are the permissions denied to a read-only identity.
// They are the escalations, not the everyday writes: an identity that cannot
// edit IAM cannot grant itself the roles that would let it do anything else,
// and the two Cloud SQL entries cover the destructive operations this tool
// exists around.
var ReadOnlyDeniedPermissions = []string{
	"iam.googleapis.com/serviceAccounts.setIamPolicy",
	"cloudresourcemanager.googleapis.com/projects.setIamPolicy",
	"cloudsql.googleapis.com/instances.update",
	"cloudsql.googleapis.com/instances.delete",
}

// denyPolicyKind is gcloud's --kind value for deny policies.
const denyPolicyKind = "denypolicies"

// DenyPolicyAttachmentPoint is the project-level attachment point. gcloud
// replaces the slashes with %2F before building the resource name, so passing
// them pre-encoded would double-encode.
func DenyPolicyAttachmentPoint(project string) string {
	return "cloudresourcemanager.googleapis.com/projects/" + project
}

// DenyPrincipal is how a service account is named in a deny rule. It is not the
// "serviceAccount:<email>" form used in allow bindings — deny policies use the
// principal:// identifier, and the project segment is a literal "-".
func DenyPrincipal(serviceAccount string) string {
	return "principal://iam.googleapis.com/projects/-/serviceAccounts/" + serviceAccount
}

// DenyPolicyID builds a policy id from the service account, so re-running setup
// for the same identity collides rather than piling up near-duplicate policies.
func DenyPolicyID(serviceAccount string) string {
	id := serviceAccount
	if at := strings.Index(id, "@"); at >= 0 {
		id = id[:at]
	}
	return "gcp-tui-deny-" + id
}

type denyRule struct {
	DeniedPrincipals  []string `json:"deniedPrincipals"`
	DeniedPermissions []string `json:"deniedPermissions"`
}

type policyRule struct {
	Description string   `json:"description,omitempty"`
	DenyRule    denyRule `json:"denyRule"`
}

type denyPolicy struct {
	Name        string       `json:"name,omitempty"`
	DisplayName string       `json:"displayName,omitempty"`
	Rules       []policyRule `json:"rules"`
}

// DenyPolicyFile renders the policy document that denies permissions to a
// service account. It is exported so `identity setup` can show the operator the
// exact document before anything is created — the same discipline run.Echo
// applies to commands.
func DenyPolicyFile(serviceAccount string, permissions []string) ([]byte, error) {
	p := denyPolicy{
		DisplayName: "gcp-tui: escalation guard",
		Rules: []policyRule{{
			Description: "Denied regardless of the roles this account holds.",
			DenyRule: denyRule{
				DeniedPrincipals:  []string{DenyPrincipal(serviceAccount)},
				DeniedPermissions: permissions,
			},
		}},
	}
	return json.MarshalIndent(p, "", "  ")
}

// CreateDenyPolicy attaches a deny policy for a service account to a project.
// This is an IAM write — callers gate it before calling.
func CreateDenyPolicy(project, serviceAccount string, permissions []string) error {
	doc, err := DenyPolicyFile(serviceAccount, permissions)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gcp-tui-deny")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		return err
	}
	_, err = run.Output("gcloud", "iam", "policies", "create", DenyPolicyID(serviceAccount),
		"--attachment-point="+DenyPolicyAttachmentPoint(project),
		"--kind="+denyPolicyKind,
		"--policy-file="+path)
	return err
}

// DeniedPermissions returns the permissions denied to a service account by the
// deny policies attached to a project, and false when the project has none
// naming it at all.
//
// It reads every policy rather than only the one gcp-tui would create: a deny
// policy written by hand, or by Terraform, protects the account just as well,
// and reporting it as missing would push the operator into creating a duplicate.
func DeniedPermissions(project, serviceAccount string) ([]string, bool, error) {
	names, err := denyPolicyIDs(project)
	if err != nil {
		return nil, false, err
	}
	principal := DenyPrincipal(serviceAccount)
	var denied []string
	found := false
	for _, id := range names {
		p, err := getDenyPolicy(project, id)
		if err != nil {
			return nil, false, err
		}
		for _, rule := range p.Rules {
			if !contains(rule.DenyRule.DeniedPrincipals, principal) {
				continue
			}
			found = true
			denied = append(denied, rule.DenyRule.DeniedPermissions...)
		}
	}
	return denied, found, nil
}

// denyPolicyIDs lists the deny policies on a project. gcloud prints the raw
// ListPolicies response, so the wrapper object and a bare array are both
// accepted rather than assuming which one this gcloud version emits.
func denyPolicyIDs(project string) ([]string, error) {
	out, err := run.Output("gcloud", "iam", "policies", "list",
		"--attachment-point="+DenyPolicyAttachmentPoint(project),
		"--kind="+denyPolicyKind, "--format=json")
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		Policies []denyPolicy `json:"policies"`
	}
	policies := []denyPolicy{}
	if err := json.Unmarshal(out, &wrapper); err == nil && wrapper.Policies != nil {
		policies = wrapper.Policies
	} else if err := json.Unmarshal(out, &policies); err != nil {
		return nil, fmt.Errorf("parse gcloud iam policies list: %w", err)
	}
	ids := make([]string, 0, len(policies))
	for _, p := range policies {
		if id := policyIDFromName(p.Name); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func getDenyPolicy(project, id string) (denyPolicy, error) {
	out, err := run.Output("gcloud", "iam", "policies", "get", id,
		"--attachment-point="+DenyPolicyAttachmentPoint(project),
		"--kind="+denyPolicyKind, "--format=json")
	if err != nil {
		return denyPolicy{}, err
	}
	var p denyPolicy
	if err := json.Unmarshal(out, &p); err != nil {
		return denyPolicy{}, fmt.Errorf("parse gcloud iam policies get: %w", err)
	}
	return p, nil
}

// policyIDFromName pulls the id off the tail of
// policies/<attachment point>/denypolicies/<id>.
func policyIDFromName(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// UserManagedKeys returns the user-managed key ids on a service account. A
// downloaded JSON key is a permanent credential: it survives every impersonation
// setting, so one key defeats the short-lived-token argument the whole model
// rests on.
func UserManagedKeys(serviceAccount string) ([]string, error) {
	out, err := run.Output("gcloud", "iam", "service-accounts", "keys", "list",
		"--iam-account="+serviceAccount, "--managed-by=user", "--format=json")
	if err != nil {
		return nil, err
	}
	var keys []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out, &keys); err != nil {
		return nil, fmt.Errorf("parse gcloud iam service-accounts keys list: %w", err)
	}
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, policyIDFromName(k.Name))
	}
	return ids, nil
}

func contains(haystack []string, want string) bool {
	for _, s := range haystack {
		if s == want {
			return true
		}
	}
	return false
}
