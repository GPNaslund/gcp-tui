package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// meOption is the picker entry for running unimpersonated. It is listed last so
// the safe choices come first, and rendered in amber for the same reason the
// header pill is: your own account is the high-privilege state.
const meOption = "me — my own gcloud account (full access)"

// identityFor resolves the identity the selected environment would run as,
// given the session override. Errors are swallowed to a "none" resolution: a
// misconfigured identity must not blank the cockpit, and the command that
// actually needs it reports the reason.
func (m Model) identityFor(e *config.Env) identity.Resolution {
	res, err := identity.Resolve(m.cfg, e, m.identityOverride)
	if err != nil {
		return identity.Resolution{}
	}
	return res
}

// armIdentity points run.Impersonate at the identity for the selected
// environment, so any gcloud call or proxy launch the cockpit makes next runs
// as it. Called before every panel fetch and every tunnel start.
func (m *Model) armIdentity() {
	run.Impersonate = m.identityFor(m.selectedEnv()).ServiceAccount()
}

// identityPill is the header badge. Unimpersonated is amber rather than neutral
// because it is the state worth noticing: running as yourself means the tool has
// whatever access you have, which is exactly what a read-only identity exists to
// avoid.
func (m Model) identityPill() string {
	res := m.identityFor(m.selectedEnv())
	if res.Identity == nil {
		return lipgloss.NewStyle().Foreground(amber).Bold(true).Render("▲ YOU — FULL ACCESS")
	}
	c := amber
	suffix := ""
	if res.Identity.ReadOnly {
		c = cool
		suffix = " READ-ONLY"
	}
	return lipgloss.NewStyle().Foreground(c).Render("▲ ") +
		lipgloss.NewStyle().Foreground(c).Bold(true).Render(shortSA(res.ServiceAccount())+suffix)
}

// shortSA trims the project-domain tail off a service account email so the pill
// stays a badge rather than a paragraph. The account id is the part that
// distinguishes one identity from another.
func shortSA(sa string) string {
	if i := strings.Index(sa, "@"); i > 0 {
		return sa[:i]
	}
	return sa
}

// identityOptions is the picker's list: every configured identity, then "me".
func (m Model) identityOptions() []string {
	opts := make([]string, 0, len(m.cfg.Identities)+1)
	for _, id := range m.cfg.Identities {
		opts = append(opts, id.Name)
	}
	return append(opts, meOption)
}

// renderIdentityPicker draws the "act as" chooser into the inspector pane.
func (m Model) renderIdentityPicker(width int) string {
	title := lipgloss.NewStyle().Foreground(cool).Bold(true).Render("ACT AS")
	rule := lipgloss.NewStyle().Foreground(line).Render(strings.Repeat("─", width))
	lines := []string{title, rule, ""}

	for i, name := range m.identityOptions() {
		marker, style := "  ", lipgloss.NewStyle().Foreground(ink)
		if i == m.identityIdx {
			marker = lipgloss.NewStyle().Foreground(cool).Render("› ")
			style = lipgloss.NewStyle().Foreground(cool).Bold(true)
		}
		if name == meOption {
			lines = append(lines, "  "+marker+lipgloss.NewStyle().Foreground(amber).Render(name))
			continue
		}
		detail := ""
		if id, ok := m.cfg.FindIdentity(name); ok {
			detail = "  " + id.ServiceAccount
			if id.ReadOnly {
				detail += "  (read-only)"
			}
		}
		lines = append(lines, wrapBlock("  "+marker+style.Render(name)+
			lipgloss.NewStyle().Foreground(muted).Render(detail), width))
	}
	return strings.Join(lines, "\n")
}

// applyIdentityChoice commits the highlighted picker entry as the session
// override and returns to the environment list.
func (m *Model) applyIdentityChoice() {
	opts := m.identityOptions()
	if m.identityIdx < 0 || m.identityIdx >= len(opts) {
		return
	}
	if opts[m.identityIdx] == meOption {
		m.identityOverride = identity.ExplicitNone
		m.toast = "acting as your own account — full access"
	} else {
		m.identityOverride = opts[m.identityIdx]
		m.toast = "acting as " + m.identityFor(m.selectedEnv()).Label()
	}
	m.armIdentity()
	m.focus = focusEnv
}
