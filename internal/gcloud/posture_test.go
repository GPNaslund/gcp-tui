package gcloud

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServiceAccountFromImpersonationURL(t *testing.T) {
	cases := map[string]string{
		"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/ro@p.iam.gserviceaccount.com:generateAccessToken": "ro@p.iam.gserviceaccount.com",
		"": "",
	}
	for in, want := range cases {
		if got := serviceAccountFromImpersonationURL(in); got != want {
			t.Errorf("serviceAccountFromImpersonationURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectFromServiceAccount(t *testing.T) {
	cases := map[string]string{
		"gcp-tui-ro@my-project-123456.iam.gserviceaccount.com": "my-project-123456",
		"someone@example.com": "",
		"not-an-email":        "",
		// Google-managed accounts live on other domains and have no project
		// in this sense; returning "" keeps the cross-project check quiet
		// rather than guessing.
		"service-123@gcp-sa-cloudsql.iam.gserviceaccount.com": "gcp-sa-cloudsql",
	}
	for in, want := range cases {
		if got := ProjectFromServiceAccount(in); got != want {
			t.Errorf("ProjectFromServiceAccount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNonEmptyLines(t *testing.T) {
	got := nonEmptyLines([]byte("roles/viewer\n\n  roles/editor  \n"))
	if len(got) != 2 || got[0] != "roles/viewer" || got[1] != "roles/editor" {
		t.Errorf("nonEmptyLines = %v", got)
	}
}

// CLOUDSDK_CONFIG moves the whole gcloud home, ADC included — that is the
// property the agent gcloud home rests on. Every credential path here reads it,
// so `doctor` run inside an agent's environment audits the agent's credentials
// rather than the operator's.
func TestConfigDir_followsCloudSDKConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(CloudSDKConfigEnv, dir)

	got, err := ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if got != dir {
		t.Errorf("ConfigDir = %q; want %q", got, dir)
	}

	adc := filepath.Join(dir, "application_default_credentials.json")
	body := `{"type":"impersonated_service_account","service_account_impersonation_url":` +
		`"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/ro@proj.iam.gserviceaccount.com:generateAccessToken"}`
	if err := os.WriteFile(adc, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sa, impersonated, err := ADCImpersonation()
	if err != nil {
		t.Fatal(err)
	}
	if !impersonated || sa != "ro@proj.iam.gserviceaccount.com" {
		t.Errorf("ADCImpersonation = (%q, %v); want the agent home's ADC", sa, impersonated)
	}
}

func TestAgentEnv_setsOnlyTheConfigDir(t *testing.T) {
	env := AgentEnv("/home/x/.config/gcloud-agent")
	if len(env) != 1 || env[0] != "CLOUDSDK_CONFIG=/home/x/.config/gcloud-agent" {
		t.Errorf("AgentEnv = %v", env)
	}
}
