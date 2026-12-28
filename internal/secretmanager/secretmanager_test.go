package secretmanager

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/run"
)

func TestShortName(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"projects/123456/secrets/DB_PASSWORD", "DB_PASSWORD"},
		{"projects/p/secrets/api-key/versions/7", "7"},
		{"NAME", "NAME"},
	}
	for _, c := range cases {
		got := shortName(c.input)
		if got != c.want {
			t.Errorf("shortName(%q) = %q; want %q", c.input, got, c.want)
		}
	}
}

func TestAccessDenialHint_pointsAtThePerSecretGrant(t *testing.T) {
	orig := run.Impersonate
	t.Cleanup(func() { run.Impersonate = orig })
	run.Impersonate = "ro@proj.iam.gserviceaccount.com"

	err := accessDenialHint("proj", "DB_PASSWORD", errors.New("exit status 1: PERMISSION_DENIED: caller lacks permission"))
	msg := err.Error()
	for _, want := range []string{
		"gcloud secrets add-iam-policy-binding DB_PASSWORD",
		"--project proj",
		"serviceAccount:ro@proj.iam.gserviceaccount.com",
		"roles/secretmanager.secretAccessor",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("hint should contain %q, got:\n%s", want, msg)
		}
	}
}

// Everything else — a missing secret, an expired token — keeps its own message.
func TestAccessDenialHint_leavesOtherErrorsAlone(t *testing.T) {
	in := errors.New("exit status 1: NOT_FOUND: Secret [nope] not found")
	if got := accessDenialHint("proj", "nope", in); got != in {
		t.Errorf("unrelated error was rewritten: %v", got)
	}
}
