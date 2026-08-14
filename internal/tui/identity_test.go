package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/doctor"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

func identityModel() Model {
	cfg := &config.Config{
		DefaultIdentity: "readonly",
		Identities: []config.Identity{
			{Name: "readonly", ServiceAccount: "cli-readonly@p.iam.gserviceaccount.com", ReadOnly: true},
			{Name: "admin", ServiceAccount: "cli-admin@p.iam.gserviceaccount.com"},
		},
		Envs: []config.Env{
			{Name: "staging", Address: "127.0.0.2", Port: 15433, Instance: "p:r:staging"},
			{Name: "prod", Address: "127.0.0.3", Port: 15434, Instance: "q:r:prod", Confirm: true, Identity: "admin"},
		},
	}
	return New(cfg, doctor.Result{GcloudInstalled: true, ProxyInstalled: true, HasADC: true, ADCValid: true})
}

func key(m Model, k string) Model {
	out, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	return out.(Model)
}

// The identity a command will run as must be visible without going looking —
// the header is the line the operator reads first.
func TestHeaderShowsTheActiveIdentity(t *testing.T) {
	m := sized(identityModel())
	if got := m.View(); !strings.Contains(got, "cli-readonly") || !strings.Contains(got, "READ-ONLY") {
		t.Errorf("header should name the active read-only identity:\n%s", strings.SplitN(got, "\n", 2)[0])
	}

	// Selecting prod, which binds the write-capable identity, must change it.
	down, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if got := down.(Model).View(); !strings.Contains(got, "cli-admin") {
		t.Errorf("header should follow the selected env's identity binding:\n%s", strings.SplitN(got, "\n", 2)[0])
	}
}

// Running unimpersonated is the high-privilege state, so it must be stated
// loudly rather than shown as an absence.
func TestHeaderCallsOutUnimpersonated(t *testing.T) {
	m := sized(New(&config.Config{Envs: []config.Env{{Name: "staging"}}}, doctor.Result{}))
	if got := m.View(); !strings.Contains(got, "FULL ACCESS") {
		t.Errorf("an unimpersonated cockpit must say so:\n%s", strings.SplitN(got, "\n", 2)[0])
	}
}

func TestIdentityPickerSwitchesTheActiveIdentity(t *testing.T) {
	orig := run.Impersonate
	t.Cleanup(func() { run.Impersonate = orig })

	m := sized(identityModel())
	if run.Impersonate != "cli-readonly@p.iam.gserviceaccount.com" {
		t.Fatalf("the config default should be armed at startup, got %q", run.Impersonate)
	}

	m = key(m, "a")
	if m.focus != focusIdentity {
		t.Fatal("`a` should open the identity picker")
	}
	if view := m.View(); !strings.Contains(view, "ACT AS") || !strings.Contains(view, meOption) {
		t.Errorf("picker should list the identities and the unimpersonated option:\n%s", view)
	}

	// Move to "admin" (second entry) and select it.
	down, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	enter, _ := down.(Model).Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = enter.(Model)

	if m.focus != focusEnv {
		t.Error("selecting an identity should return to the environment list")
	}
	if m.identityOverride != "admin" {
		t.Errorf("override = %q, want admin", m.identityOverride)
	}
	if run.Impersonate != "cli-admin@p.iam.gserviceaccount.com" {
		t.Errorf("the chosen identity must be armed for the next gcloud call, got %q", run.Impersonate)
	}
	// The override must beat the per-env binding, not just the default.
	if got := m.identityFor(m.selectedEnv()); got.Source != identity.SourceOverride {
		t.Errorf("source = %q, want override", got.Source)
	}
}

// Choosing "me" is a deliberate act, distinct from never having chosen: it must
// disarm impersonation even though the config declares a default.
func TestIdentityPickerCanSelectUnimpersonated(t *testing.T) {
	orig := run.Impersonate
	t.Cleanup(func() { run.Impersonate = orig })

	m := sized(identityModel())
	m = key(m, "a")
	for i := 0; i < len(m.identityOptions())-1; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(Model)
	}
	enter, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = enter.(Model)

	if m.identityOverride != identity.ExplicitNone {
		t.Errorf("override = %q, want an explicit none", m.identityOverride)
	}
	if run.Impersonate != "" {
		t.Errorf("impersonation should be disarmed, got %q", run.Impersonate)
	}
	if !strings.Contains(m.View(), "FULL ACCESS") {
		t.Error("the header must switch to the full-access warning")
	}
}
