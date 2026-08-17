package cli

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gpnaslund/gcp-tui/internal/doctor"
)

func captureOut(t *testing.T) *bytes.Buffer {
	t.Helper()
	orig := out
	buf := &bytes.Buffer{}
	out = buf
	t.Cleanup(func() { out = orig })
	return buf
}

func TestPrintFindings_cleanRunSaysSoAndOffersDeep(t *testing.T) {
	buf := captureOut(t)
	printFindings(nil, false)

	got := buf.String()
	if !strings.Contains(got, "nothing to report") {
		t.Errorf("clean run should say so, got %q", got)
	}
	if !strings.Contains(got, "--deep") {
		t.Errorf("a shallow clean run must not imply GCP was checked, got %q", got)
	}
}

func TestPrintFindings_deepRunDoesNotSuggestDeep(t *testing.T) {
	buf := captureOut(t)
	printFindings(nil, true)

	if strings.Contains(buf.String(), "--deep") {
		t.Errorf("deep run should not suggest --deep, got %q", buf.String())
	}
}

func TestPrintFindings_showsIDAndFix(t *testing.T) {
	buf := captureOut(t)
	printFindings([]doctor.Check{{
		ID:      "gcloud-impersonation-unset",
		Level:   "warn",
		Finding: "gcloud itself is not impersonating",
		Detail:  "anything outside this tool runs as you",
		Fix:     []string{"gcloud", "config", "set", "auth/impersonate_service_account", "ro@p.iam.gserviceaccount.com"},
		Env:     "staging",
	}}, true)

	got := buf.String()
	for _, want := range []string{
		"gcloud itself is not impersonating",
		"[staging]",
		"fix: gcloud config set auth/impersonate_service_account ro@p.iam.gserviceaccount.com",
		"id:  gcloud-impersonation-unset",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}

// --fix must never run anything the operator declined.
func TestApplyFixes_declinedFixDoesNotRun(t *testing.T) {
	captureOut(t)
	origConfirm := confirmRun
	t.Cleanup(func() { confirmRun = origConfirm })

	asked := 0
	confirmRun = func(string) bool { asked++; return false }

	err := applyFixes([]doctor.Check{{
		ID:      "gcloud-impersonation-unset",
		Finding: "not impersonating",
		// A command that would fail loudly if it ever ran.
		Fix: []string{"false"},
	}})
	if err != nil {
		t.Fatalf("applyFixes returned %v", err)
	}
	if asked != 1 {
		t.Errorf("asked %d times, want 1", asked)
	}
}

func TestApplyFixes_findingsWithoutFixesAreReported(t *testing.T) {
	buf := captureOut(t)
	origConfirm := confirmRun
	t.Cleanup(func() { confirmRun = origConfirm })
	confirmRun = func(string) bool {
		t.Error("should not prompt for a finding with no fix")
		return false
	}

	if err := applyFixes([]doctor.Check{{ID: "operator-holds-broad-access", Finding: "you hold owner"}}); err != nil {
		t.Fatalf("applyFixes returned %v", err)
	}
	if !strings.Contains(buf.String(), "Nothing here has an automatic fix") {
		t.Errorf("expected a note that nothing is automatable, got %q", buf.String())
	}
}

func TestWrapDetail_breaksOnWordsAndKeepsEverything(t *testing.T) {
	in := strings.Repeat("word ", 40)
	lines := wrapDetail(in)
	if len(lines) < 2 {
		t.Fatalf("expected wrapping, got %d line(s)", len(lines))
	}
	for _, l := range lines {
		if utf8.RuneCountInString(l) > 76 {
			t.Errorf("line over width: %q", l)
		}
	}
	if got := strings.Join(lines, " ") + " "; got != in {
		t.Errorf("wrapping lost content:\n got %q\nwant %q", got, in)
	}
}
