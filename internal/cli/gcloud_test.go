package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// newGcloudFixture puts a fake gcloud on PATH that records its arguments, one
// per line, and exits with code 4 when asked to "fail".
func newGcloudFixture(t *testing.T) (recorded func() []string) {
	t.Helper()
	origBanner, origImp, origActive, origID := bannerOut, run.Impersonate, activeIdentity, flagIdentity
	t.Cleanup(func() {
		bannerOut, run.Impersonate, activeIdentity, flagIdentity = origBanner, origImp, origActive, origID
		run.DryRun, flagDryRun = false, false
	})
	bannerOut = devNull(t)
	stubGate(t, false, false, false) // no terminal: the role decides, not a prompt

	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + log + "'\n[ \"$2\" = fail ] && exit 4\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := &config.Config{
		Identities: []config.Identity{
			{Name: "ro", ServiceAccount: "ro@p.iam.gserviceaccount.com", ReadOnly: true},
			{Name: "rw", ServiceAccount: "rw@p.iam.gserviceaccount.com"},
		},
		Envs: []config.Env{
			{Name: "prod", Project: "my-prod", Address: "127.0.0.3", Port: 15434, Instance: "p:r:prod", Confirm: true, Identity: "ro"},
			{Name: "bare", Project: "my-bare", Address: "127.0.0.4", Port: 15435, Instance: "p:r:bare"},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return func() []string {
		b, err := os.ReadFile(log)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

func gcpTUI(args ...string) error {
	root := newRoot()
	root.SetArgs(args)
	return root.Execute()
}

func TestGcloudRunsAsTheRole(t *testing.T) {
	const ro = "--impersonate-service-account=ro@p.iam.gserviceaccount.com"
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"gcloud's own flags are passed on",
			[]string{"gcloud", "prod", "run", "services", "list", "--format=json", "--dry-run"},
			[]string{"--project=my-prod", "run", "services", "list", "--format=json", "--dry-run", ro}},
		{"another role by name",
			[]string{"--identity", "rw", "gcloud", "prod", "run", "services", "list"},
			[]string{"--project=my-prod", "run", "services", "list", "--impersonate-service-account=rw@p.iam.gserviceaccount.com"}},
		{"the role stays gcloud's flag when the command has its own --",
			[]string{"gcloud", "prod", "compute", "ssh", "vm", "--", "ls", "-la"},
			[]string{"--project=my-prod", "compute", "ssh", "vm", ro, "--", "ls", "-la"}},
		{"the environment's role comes last, so it wins over one in the command",
			[]string{"gcloud", "prod", "run", "services", "list", "--impersonate-service-account=owner@p"},
			[]string{"--project=my-prod", "run", "services", "list", "--impersonate-service-account=owner@p", ro}},
		{"only the first -- counts",
			[]string{"gcloud", "prod", "compute", "ssh", "vm", "--", "sh", "-c", "--", "x"},
			[]string{"--project=my-prod", "compute", "ssh", "vm", ro, "--", "sh", "-c", "--", "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorded := newGcloudFixture(t)
			if err := gcpTUI(tt.args...); err != nil {
				t.Fatal(err)
			}
			if got := recorded(); strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("gcloud got\n  %q\nwant\n  %q", got, tt.want)
			}
		})
	}
}

func TestGcloudPassesOnTheExitCode(t *testing.T) {
	newGcloudFixture(t)
	var exit ExitCodeError
	if err := gcpTUI("gcloud", "prod", "fail"); !errors.As(err, &exit) || exit.Code != 4 {
		t.Fatalf("want exit code 4, got %v", err)
	}
}

func TestGcloudNeedsARole(t *testing.T) {
	for _, args := range [][]string{
		{"gcloud", "bare", "projects", "list"},
		{"--identity=", "gcloud", "prod", "projects", "list"},
	} {
		recorded := newGcloudFixture(t)
		if err := gcpTUI(args...); err == nil || !strings.Contains(err.Error(), "no role") {
			t.Errorf("%v: want a refusal that says there is no role, got %v", args, err)
		}
		if got := recorded(); got != nil {
			t.Errorf("%v: gcloud ran without a role: %q", args, got)
		}
	}
}

func TestGcloudDryRunRunsNothing(t *testing.T) {
	recorded := newGcloudFixture(t)
	if err := gcpTUI("--dry-run", "gcloud", "prod", "projects", "list"); !errors.Is(err, run.ErrDryRun) {
		t.Fatalf("want a dry run, got %v", err)
	}
	if got := recorded(); got != nil {
		t.Errorf("gcloud ran in a dry run: %q", got)
	}
}
