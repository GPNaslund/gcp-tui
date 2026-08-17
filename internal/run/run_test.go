package run

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func setupDryRun(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	DryRun = true
	dryRunOut = buf
	t.Cleanup(func() {
		DryRun = false
		dryRunOut = os.Stdout
	})
	return buf
}

func TestOutputDryRun(t *testing.T) {
	buf := setupDryRun(t)

	out, err := Output("gcloud", "projects", "list")

	if !errors.Is(err, ErrDryRun) {
		t.Fatalf("expected ErrDryRun, got %v", err)
	}
	if out != nil {
		t.Fatalf("expected nil output, got %q", out)
	}
	printed := buf.String()
	if !strings.Contains(printed, "gcloud projects list") {
		t.Fatalf("expected command in output, got %q", printed)
	}
}

func TestOutputInputDryRun(t *testing.T) {
	buf := setupDryRun(t)

	secret := []byte("super-secret-value")
	out, err := OutputInput(secret, "gcloud", "secrets", "versions", "add", "my-secret")

	if !errors.Is(err, ErrDryRun) {
		t.Fatalf("expected ErrDryRun, got %v", err)
	}
	if out != nil {
		t.Fatalf("expected nil output, got %q", out)
	}
	printed := buf.String()
	if !strings.Contains(printed, "gcloud secrets versions add my-secret") {
		t.Fatalf("expected command in output, got %q", printed)
	}
	if strings.Contains(printed, "super-secret-value") {
		t.Fatalf("dry-run output must NOT contain the input bytes, got %q", printed)
	}
}

// TestOutputFoldsStderrIntoError covers the MCP-facing fix: a failing command's
// stderr must travel in the returned error (not vanish to this process's
// stderr), while the error still unwraps to *exec.ExitError.
func TestOutputFoldsStderrIntoError(t *testing.T) {
	_, err := Output("sh", "-c", "echo 'boom-diagnostic' >&2; exit 3")
	if err == nil {
		t.Fatal("expected an error from a failing command")
	}
	if !strings.Contains(err.Error(), "boom-diagnostic") {
		t.Fatalf("error should carry the command's stderr; got: %v", err)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("error should still wrap *exec.ExitError; got %T", err)
	}
}

func TestOutputReturnsStdoutOnSuccess(t *testing.T) {
	out, err := Output("sh", "-c", "printf hello")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("got %q, want %q", out, "hello")
	}
}

func TestWithImpersonation(t *testing.T) {
	tests := []struct {
		name        string
		impersonate string
		cmd         string
		args        []string
		want        []string
	}{
		{
			name: "no identity leaves the command untouched",
			cmd:  "gcloud", args: []string{"sql", "databases", "list"},
			want: []string{"sql", "databases", "list"},
		},
		{
			name:        "a gcloud read carries the flag",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "gcloud", args: []string{"sql", "databases", "list", "--format=json"},
			want: []string{"sql", "databases", "list", "--format=json", "--impersonate-service-account=ro@p.iam.gserviceaccount.com"},
		},
		{
			// auth manages the credential impersonation is minted from; adding
			// the flag there breaks the login flow rather than restricting it.
			name:        "gcloud auth login is never impersonated",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "gcloud", args: []string{"auth", "login"},
			want: []string{"auth", "login"},
		},
		{
			name:        "gcloud auth application-default login is never impersonated",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "gcloud", args: []string{"auth", "application-default", "print-access-token"},
			want: []string{"auth", "application-default", "print-access-token"},
		},
		{
			name:        "gcloud auth list is never impersonated",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "gcloud", args: []string{"auth", "list", "--format=json"},
			want: []string{"auth", "list", "--format=json"},
		},
		{
			// the proxy takes the flag too, but proxy.Command adds it itself;
			// run must not double it up.
			name:        "non-gcloud binaries are untouched",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "cloud-sql-proxy", args: []string{"--address", "127.0.0.2"},
			want: []string{"--address", "127.0.0.2"},
		},
		{
			name:        "an empty arg list is untouched",
			impersonate: "ro@p.iam.gserviceaccount.com",
			cmd:         "gcloud", args: nil,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := Impersonate
			Impersonate = tt.impersonate
			t.Cleanup(func() { Impersonate = old })

			got := withImpersonation(tt.cmd, tt.args)
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// The caller's slice must not be aliased or mutated: gcloud adapters build args
// into a local and would otherwise see the flag appear in their own slice.
func TestWithImpersonationDoesNotMutateTheCallersArgs(t *testing.T) {
	old := Impersonate
	Impersonate = "ro@p.iam.gserviceaccount.com"
	t.Cleanup(func() { Impersonate = old })

	args := make([]string, 3, 8) // spare capacity: an in-place append would be invisible otherwise
	copy(args, []string{"sql", "databases", "list"})

	_ = withImpersonation("gcloud", args)
	if len(args) != 3 || args[2] != "list" {
		t.Fatalf("caller's args were mutated: %v", args)
	}
}

// The flag must reach the echoed command line — impersonation being visible in
// what gets printed is how the operator knows which identity a call ran as.
func TestImpersonationAppearsInTheEchoedCommand(t *testing.T) {
	buf := setupDryRun(t)
	old := Impersonate
	Impersonate = "ro@p.iam.gserviceaccount.com"
	t.Cleanup(func() { Impersonate = old })

	_, _ = Output("gcloud", "sql", "databases", "list")
	if !strings.Contains(buf.String(), "--impersonate-service-account=ro@p.iam.gserviceaccount.com") {
		t.Errorf("the impersonation flag must be visible in the printed command, got %q", buf.String())
	}
}

// NoImpersonation must produce an explicitly empty flag rather than no flag:
// with gcloud's auth/impersonate_service_account property set, omitting the flag
// means "as that service account", not "as you".
func TestWithImpersonation_noImpersonationOverridesAmbient(t *testing.T) {
	orig := Impersonate
	t.Cleanup(func() { Impersonate = orig })

	Impersonate = NoImpersonation
	got := withImpersonation("gcloud", []string{"secrets", "list"})
	want := "--impersonate-service-account="
	if len(got) != 3 || got[2] != want {
		t.Errorf("withImpersonation = %v, want the last arg to be %q", got, want)
	}
}

// Empty stays "add no flag at all": a config that declares no identities has no
// business overriding a property the operator set deliberately.
func TestWithImpersonation_emptyAddsNoFlag(t *testing.T) {
	orig := Impersonate
	t.Cleanup(func() { Impersonate = orig })

	Impersonate = ""
	if got := withImpersonation("gcloud", []string{"secrets", "list"}); len(got) != 2 {
		t.Errorf("withImpersonation = %v, want the args untouched", got)
	}
}

// `gcloud auth` manages the credential impersonation is minted from, so it is
// exempt from the flag in both directions.
func TestWithImpersonation_noImpersonationSkipsAuthSubcommands(t *testing.T) {
	orig := Impersonate
	t.Cleanup(func() { Impersonate = orig })

	Impersonate = NoImpersonation
	if got := withImpersonation("gcloud", []string{"auth", "list"}); len(got) != 2 {
		t.Errorf("withImpersonation = %v, want auth left alone", got)
	}
}

// `gcloud config get auth/impersonate_service_account` must be read without the
// flag: the flag overrides the property, so the probe would report its own value
// back and the audit would call a configured setup unconfigured.
func TestWithImpersonation_skipsConfigSubcommand(t *testing.T) {
	orig := Impersonate
	t.Cleanup(func() { Impersonate = orig })

	for _, imp := range []string{NoImpersonation, "sa@p.iam.gserviceaccount.com"} {
		Impersonate = imp
		if got := withImpersonation("gcloud", []string{"config", "get", "auth/impersonate_service_account"}); len(got) != 3 {
			t.Errorf("Impersonate=%q: withImpersonation = %v, want the args untouched", imp, got)
		}
	}
}
