package gcloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

// ServiceAccount is one service account in a project.
type ServiceAccount struct {
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	Disabled    bool   `json:"disabled"`
}

// ListServiceAccounts returns the service accounts in a project.
func ListServiceAccounts(project string) ([]ServiceAccount, error) {
	out, err := run.Output("gcloud", "iam", "service-accounts", "list", "--project", project, "--format=json")
	if err != nil {
		return nil, err
	}
	var sas []ServiceAccount
	if err := json.Unmarshal(out, &sas); err != nil {
		return nil, fmt.Errorf("parse gcloud iam service-accounts list: %w", err)
	}
	return sas, nil
}

// CreateServiceAccount creates a service account and returns its email. id is
// the short account id, not the full email.
func CreateServiceAccount(project, id, displayName string) (string, error) {
	_, err := run.Output("gcloud", "iam", "service-accounts", "create", id,
		"--project", project, "--display-name", displayName, "--format=json")
	if err != nil {
		return "", err
	}
	return ServiceAccountEmail(project, id), nil
}

// ServiceAccountEmail builds the email a service account id resolves to in a
// project. gcloud derives it the same way, so we do not need a round trip.
func ServiceAccountEmail(project, id string) string {
	return id + "@" + project + ".iam.gserviceaccount.com"
}

// AddProjectIAMBinding grants member a role on a project. This is an IAM policy
// write — callers gate it before calling.
func AddProjectIAMBinding(project, member, role string) error {
	_, err := run.Output("gcloud", "projects", "add-iam-policy-binding", project,
		"--member", member, "--role", role, "--condition=None", "--format=json")
	return err
}

// AddServiceAccountIAMBinding grants member a role *on the service account
// itself* — the binding that lets a user mint tokens for it
// (roles/iam.serviceAccountTokenCreator). This is what makes impersonation
// possible at all, and is distinct from what the service account can then do.
func AddServiceAccountIAMBinding(project, serviceAccount, member, role string) error {
	_, err := run.Output("gcloud", "iam", "service-accounts", "add-iam-policy-binding", serviceAccount,
		"--project", project, "--member", member, "--role", role, "--format=json")
	return err
}

// ImpersonationWorks reports whether the caller can currently mint an access
// token as the given service account. It is the only honest check: the IAM
// binding existing does not mean it has propagated, and propagation can take up
// to a minute after the grant.
//
// A non-zero exit is the answer, not an error to propagate — the same shape as
// ADCValid and AccountValid. The stderr is returned alongside so a caller can
// show why (missing binding, disabled account, expired credentials).
func ImpersonationWorks(serviceAccount string) (bool, string, error) {
	// The flag is passed explicitly rather than through run.Impersonate,
	// because run deliberately never impersonates `gcloud auth` subcommands.
	_, err := run.Output("gcloud", "auth", "print-access-token",
		"--impersonate-service-account="+serviceAccount)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return false, err.Error(), nil
		}
		return false, "", err
	}
	return true, "", nil
}

// ServiceAccountRoles returns the project-level roles granted to a service
// account, so the operator can see what an identity can actually do rather than
// trusting the readonly flag in their own config.
func ServiceAccountRoles(project, serviceAccount string) ([]string, error) {
	out, err := run.Output("gcloud", "projects", "get-iam-policy", project,
		"--flatten=bindings[].members",
		"--filter=bindings.members:serviceAccount:"+serviceAccount,
		"--format=value(bindings.role)")
	if err != nil {
		return nil, err
	}
	var roles []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			roles = append(roles, line)
		}
	}
	return roles, nil
}
