package gcloud

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

// ConfigGet reads a gcloud config property, returning "" when it is unset.
// gcloud prints the literal string "(unset)" to stdout for a missing property
// rather than failing, so that sentinel is normalised here — every caller wants
// "is it set, and to what".
func ConfigGet(property string) (string, error) {
	out, err := run.Output("gcloud", "config", "get", property)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(out))
	if v == "(unset)" {
		return "", nil
	}
	return v, nil
}

// ADCImpersonation reports the service account baked into Application Default
// Credentials, if any.
//
// This is a separate question from gcloud's own impersonation setting.
// CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT and auth/impersonate_service_account
// are read by the gcloud CLI only; client libraries, Terraform and the proxy
// authenticate through ADC and are unaffected by them. An ADC file created with
// `--impersonate-service-account` has type "impersonated_service_account" and
// carries the target in service_account_impersonation_url.
func ADCImpersonation() (string, bool, error) {
	path, err := adcPath()
	if err != nil {
		return "", false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	var adc struct {
		Type string `json:"type"`
		URL  string `json:"service_account_impersonation_url"`
	}
	if err := json.Unmarshal(raw, &adc); err != nil {
		// A malformed ADC file is ADCValid's problem to report, not this
		// function's; "not impersonated" is the honest answer here.
		return "", false, nil
	}
	if adc.Type != "impersonated_service_account" || adc.URL == "" {
		return "", false, nil
	}
	return serviceAccountFromImpersonationURL(adc.URL), true, nil
}

// adcPath is where Application Default Credentials live for this process. It
// follows CLOUDSDK_CONFIG (see ConfigDir), so an audit run inside the agent's
// gcloud home reads the agent's ADC and not the operator's.
func adcPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "application_default_credentials.json"), nil
}

// serviceAccountFromImpersonationURL pulls the account out of the IAM
// generateAccessToken URL, whose tail is
// ".../serviceAccounts/<email>:generateAccessToken".
func serviceAccountFromImpersonationURL(url string) string {
	tail := url
	if i := strings.LastIndex(url, "/serviceAccounts/"); i >= 0 {
		tail = url[i+len("/serviceAccounts/"):]
	}
	if i := strings.Index(tail, ":"); i >= 0 {
		tail = tail[:i]
	}
	return tail
}

// MemberRoles returns the project-level roles granted to any IAM member —
// "user:someone@example.com" as readily as "serviceAccount:sa@project...".
func MemberRoles(project, member string) ([]string, error) {
	out, err := run.Output("gcloud", "projects", "get-iam-policy", project,
		"--flatten=bindings[].members",
		"--filter=bindings.members:"+member,
		"--format=value(bindings.role)")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

// TokenCreators returns the members holding roles/iam.serviceAccountTokenCreator
// on a service account — that is, everyone who can impersonate it. The binding
// lives on the service account resource, not the project, which is why it needs
// its own lookup rather than falling out of MemberRoles.
func TokenCreators(project, serviceAccount string) ([]string, error) {
	out, err := run.Output("gcloud", "iam", "service-accounts", "get-iam-policy", serviceAccount,
		"--project", project,
		"--flatten=bindings[].members",
		"--filter=bindings.role:roles/iam.serviceAccountTokenCreator",
		"--format=value(bindings.members)")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

func nonEmptyLines(out []byte) []string {
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// ProjectFromServiceAccount extracts the owning project from a service account
// email of the form <id>@<project>.iam.gserviceaccount.com. It returns "" for
// anything else, including Google-managed accounts on other domains.
func ProjectFromServiceAccount(email string) string {
	at := strings.Index(email, "@")
	if at < 0 {
		return ""
	}
	host := email[at+1:]
	const suffix = ".iam.gserviceaccount.com"
	if !strings.HasSuffix(host, suffix) {
		return ""
	}
	return strings.TrimSuffix(host, suffix)
}
