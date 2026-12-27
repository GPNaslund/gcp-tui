package gcloud

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

// CloudSDKConfigEnv relocates gcloud's entire config directory for a process.
// It moves the active configuration *and* Application Default Credentials
// together, which is what makes it the right lever here: ADC has one
// well-known path per config directory, so scoping the directory is the only
// way to give a process its own ADC without disturbing the operator's.
//
// Verified against the SDK on disk rather than from memory: gcloud reads it in
// lib/googlecloudsdk/core/config.py (_GetGlobalConfigDir), and google-auth —
// the library Terraform, client libraries and cloud-sql-proxy find ADC through
// — reads the same variable in lib/third_party/google/auth/_cloud_sdk.py
// (get_config_path, get_application_default_credentials_path).
const CloudSDKConfigEnv = "CLOUDSDK_CONFIG"

// DefaultAgentConfigDir is the gcloud home to hand an agent: a sibling of the
// operator's own, so neither can change the other by accident.
func DefaultAgentConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gcloud-agent"), nil
}

// AgentEnv is the environment that puts a process in the agent's gcloud home.
func AgentEnv(dir string) run.Env {
	return run.Env{CloudSDKConfigEnv + "=" + dir}
}

// ConfigDir reports the gcloud config directory this process would use, which
// is the agent's own when CLOUDSDK_CONFIG is set. Every read of a credential
// file goes through here so that `gcp-tui doctor` run *inside* the agent's
// environment audits the agent's credentials rather than the operator's.
func ConfigDir() (string, error) {
	if dir := os.Getenv(CloudSDKConfigEnv); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gcloud"), nil
}

// SetupAgentHome creates a gcloud home that impersonates a service account for
// everything run inside it: the gcloud CLI through
// auth/impersonate_service_account, and everything else through an impersonated
// ADC file. The ADC login is interactive — it opens a browser — so it runs
// wired to the terminal.
//
// It is not a boundary. The directory still holds the operator's own user
// credential, because impersonation has to be sourced from somewhere, and a
// process that unsets the variable is back to full access. What makes that
// tolerable is the deny policy (CreateDenyPolicy), which binds the service
// account no matter who reaches it. Callers must say this out loud.
func SetupAgentHome(dir, project, serviceAccount string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	env := AgentEnv(dir)
	if project != "" {
		if _, err := run.OutputEnv(env, "gcloud", "config", "set", "project", project); !ranOK(err) {
			return err
		}
	}
	if _, err := run.OutputEnv(env, "gcloud", "config", "set", "auth/impersonate_service_account", serviceAccount); !ranOK(err) {
		return err
	}
	if err := run.InheritEnv(env, "gcloud", "auth", "application-default", "login",
		"--impersonate-service-account="+serviceAccount); !ranOK(err) {
		return err
	}
	return nil
}

// ranOK treats a dry run as success so that --dry-run prints all three commands
// rather than stopping at the first. The three together are the posture; seeing
// only the first would misrepresent what setting up the agent home does.
func ranOK(err error) bool {
	return err == nil || errors.Is(err, run.ErrDryRun)
}
