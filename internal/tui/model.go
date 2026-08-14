// Package tui is the interactive cockpit: a master-detail view over the same
// core (config, doctor, proxy, secret) the CLI uses. It owns the screen; tunnels
// run as tracked background proxies (proxy.StartBackground) so several can be
// live at once while the cockpit stays interactive. They are session-scoped:
// every tracked tunnel is SIGTERMed on quit (die-on-quit), so a normal exit
// never leaks a proxy.
package tui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/atotto/clipboard"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/doctor"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/proxy"
	"github.com/gpnaslund/gcp-tui/internal/secret"
)

// maxTunnelLines caps the per-env streamed-output ring buffer so a long-running
// proxy can't grow the cockpit's memory without bound. The oldest lines are
// dropped once the cap is hit.
const maxTunnelLines = 1000

type focusZone int

const (
	focusEnv focusZone = iota
	focusProfiles
	focusConfirm
	focusIdentity
)

// tunnel is one tracked background proxy this cockpit started: the running cmd,
// the reader draining its combined stdout+stderr, a persistent bufio.Reader over
// that reader (kept on the struct, not re-created per read, so no buffered bytes
// are lost between reads), and the captured output as a ring-capped line buffer.
type tunnel struct {
	cmd    *exec.Cmd
	reader io.ReadCloser
	buf    *bufio.Reader
	lines  []string
}

// Model is the cockpit state.
type Model struct {
	cfg  *config.Config
	doc  doctor.Result
	live map[string]bool // env name -> slot currently has a listener

	// tunnels tracks background proxies this cockpit started, keyed by env name.
	// They are session-scoped: killAllTunnels SIGTERMs every entry on quit.
	tunnels map[string]*tunnel

	// panelTunnelEnv names the env whose live tunnel log the panel currently shows
	// (empty when the panel shows something else or is closed). tunnelLogMsg only
	// updates the viewport when its env matches this, so background draining of a
	// closed tunnel never disturbs another panel.
	panelTunnelEnv string

	w, h    int
	envIdx  int
	profIdx int
	focus   focusZone

	confirmInput string
	toast        string

	// identityOverride is the session-level "act as" choice, taking precedence
	// over the per-env binding and the config default. identity.Unset means no
	// choice has been made, which is not the same as choosing to run as
	// yourself (identity.ExplicitNone).
	identityOverride string
	identityIdx      int

	panel panel
}

type tunnelExitedMsg struct {
	env string
	err error
}

// tunnelLogMsg carries one line of a tunnel's streamed output back into Update.
// err is non-nil at end of stream (io.EOF when the proxy exited and closed its
// write end); on err the read loop stops re-issuing readTunnelLine.
type tunnelLogMsg struct {
	env  string
	line string
	err  error
}
type reloadMsg struct{}

// New builds a cockpit over already-loaded config and doctor state.
func New(cfg *config.Config, doc doctor.Result) Model {
	m := Model{cfg: cfg, doc: doc, focus: focusEnv, identityOverride: identity.Unset}
	m.refreshLive()
	m.armIdentity()
	return m
}

func (m Model) Init() tea.Cmd { return nil }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		w, h := m.panelViewportSize()
		m.panel.vp.Width, m.panel.vp.Height = w, h
		// Re-flow the retained content to the new width. Without this a resize
		// only moves the window the viewport clips through, so text that ran off
		// the right edge stays lost.
		m.panel.rewrap(w)
		if m.panelTunnelEnv != "" {
			m.panel.vp.GotoBottom() // a tunnel panel follows the tail
		}
		return m, nil
	case panelDataMsg:
		m.panel.loading = false
		m.panel.err = msg.err
		if msg.title != "" {
			m.panel.title = msg.title
		}
		if msg.err == nil {
			w, _ := m.panelViewportSize()
			m.panel.setContent(msg.content, w)
			m.panel.vp.GotoTop()
		}
		return m, nil
	case tunnelExitedMsg:
		if t := m.tunnels[msg.env]; t != nil && t.reader != nil {
			_ = t.reader.Close() // release the pipe fd; the read loop already saw EOF
		}
		delete(m.tunnels, msg.env)
		if m.panelTunnelEnv == msg.env {
			m.panelTunnelEnv = ""
		}
		m.refreshLive()
		if msg.err != nil {
			m.toast = "tunnel exited: " + msg.env + " (" + msg.err.Error() + ")"
		} else {
			m.toast = "tunnel exited: " + msg.env
		}
		return m, nil
	case tunnelLogMsg:
		return m.handleTunnelLog(msg)
	case reloadMsg:
		if cfg, err := config.Load(); err == nil {
			m.cfg = cfg
		}
		m.doc, _ = doctor.Inspect()
		m.clampIdx()
		m.refreshLive()
		return m, nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.toast = ""
	key := msg.String()

	if m.panel.open {
		switch key {
		case "esc", "q":
			m.panel.open = false
		case "ctrl+c":
			m.killAllTunnels()
			return m, tea.Quit
		case "x":
			// Stop the tunnel whose log panel is currently open; keep the
			// panel open so the shutdown lines stream in and the env flips
			// to idle via tunnelExitedMsg. For read panels (panelTunnelEnv
			// is "") fall through to viewport scrolling.
			if m.panelTunnelEnv != "" {
				return m, m.stopTunnel(m.panelTunnelEnv)
			}
			var cmd tea.Cmd
			m.panel.vp, cmd = m.panel.vp.Update(msg)
			return m, cmd
		default:
			var cmd tea.Cmd
			m.panel.vp, cmd = m.panel.vp.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if m.focus == focusIdentity {
		opts := m.identityOptions()
		switch key {
		case "esc", "a", "q":
			m.focus = focusEnv
		case "up", "k":
			m.identityIdx = clamp(m.identityIdx-1, 0, len(opts)-1)
		case "down", "j":
			m.identityIdx = clamp(m.identityIdx+1, 0, len(opts)-1)
		case "enter":
			m.applyIdentityChoice()
		case "ctrl+c":
			m.killAllTunnels()
			return m, tea.Quit
		}
		return m, nil
	}

	// focusConfirm is the interactive prod gate: the TUI equivalent of authorizeWrite.
	// The user must type the env name before startBackgroundTunnel is called. No
	// tunnel runs for confirm=true envs until this check passes.
	if m.focus == focusConfirm {
		switch key {
		case "esc":
			m.focus, m.confirmInput = focusEnv, ""
		case "enter":
			e := m.selectedEnv()
			if e != nil && m.confirmInput == e.Name {
				m.focus, m.confirmInput = focusEnv, ""
				return m.startBackgroundTunnel(*e)
			}
			m.toast, m.confirmInput = "confirmation did not match", ""
		case "backspace":
			if n := len(m.confirmInput); n > 0 {
				m.confirmInput = m.confirmInput[:n-1]
			}
		default:
			if len(key) == 1 {
				m.confirmInput += key
			}
		}
		return m, nil
	}

	switch key {
	case "q", "ctrl+c":
		m.killAllTunnels()
		return m, tea.Quit
	case "up", "k":
		if m.focus == focusProfiles {
			m.profIdx = clamp(m.profIdx-1, 0, m.profCount()-1)
		} else {
			m.envIdx, m.profIdx = clamp(m.envIdx-1, 0, len(m.cfg.Envs)-1), 0
		}
	case "down", "j":
		if m.focus == focusProfiles {
			m.profIdx = clamp(m.profIdx+1, 0, m.profCount()-1)
		} else {
			m.envIdx, m.profIdx = clamp(m.envIdx+1, 0, len(m.cfg.Envs)-1), 0
		}
	case "tab", "right", "l":
		if m.focus == focusEnv && m.profCount() > 0 {
			m.focus = focusProfiles
			m.profIdx = clamp(m.profIdx, 0, m.profCount()-1)
		}
	case "left", "h", "esc":
		m.focus = focusEnv
	case "enter":
		e := m.selectedEnv()
		if e == nil {
			return m, nil
		}
		if m.focus == focusProfiles {
			m.copyConn(e, m.selectedProfile())
			return m, nil
		}
		// Already tracked → reopen its streaming log panel instead of restarting.
		if m.tunnels[e.Name] != nil {
			m.openTunnelPanel(e.Name)
			return m, nil
		}
		if e.Confirm {
			m.focus, m.confirmInput = focusConfirm, ""
			return m, nil
		}
		return m.startBackgroundTunnel(*e)
	case "c":
		e := m.selectedEnv()
		if e == nil {
			return m, nil
		}
		m.copyConn(e, m.selectedProfile())
	case "p":
		if e := m.selectedEnv(); e != nil {
			return m, execSelf("profile", "add", e.Name)
		}
	case "a":
		m.focus, m.identityIdx = focusIdentity, 0
	case "i":
		return m, execSelf("init")
	case "s":
		if e := m.selectedEnv(); e != nil {
			return m, execSelf("secrets", "pull", e.Name)
		}
	case "L":
		if e := m.selectedEnv(); e != nil {
			m.panel.open, m.panel.loading, m.panel.err = true, true, nil
			m.panelTunnelEnv = ""
			m.panel.title = "logs: " + e.Name
			w, h := m.panelViewportSize()
			m.panel.vp = viewport.New(w, h)
			m.armIdentity()
			return m, fetchLogsCmd(*e)
		}
	case "D":
		if e := m.selectedEnv(); e != nil {
			m.panel.open, m.panel.loading, m.panel.err = true, true, nil
			m.panelTunnelEnv = ""
			m.panel.title = "databases: " + e.Name
			w, h := m.panelViewportSize()
			m.panel.vp = viewport.New(w, h)
			m.armIdentity()
			return m, fetchDatabasesCmd(*e)
		}
	case "U":
		if e := m.selectedEnv(); e != nil {
			m.panel.open, m.panel.loading, m.panel.err = true, true, nil
			m.panelTunnelEnv = ""
			m.panel.title = "users: " + e.Name
			w, h := m.panelViewportSize()
			m.panel.vp = viewport.New(w, h)
			m.armIdentity()
			return m, fetchUsersCmd(*e)
		}
	case "I":
		if e := m.selectedEnv(); e != nil {
			m.panel.open, m.panel.loading, m.panel.err = true, true, nil
			m.panelTunnelEnv = ""
			m.panel.title = "instance: " + e.Name
			w, h := m.panelViewportSize()
			m.panel.vp = viewport.New(w, h)
			m.armIdentity()
			return m, fetchDescribeCmd(*e, w)
		}
	case "B":
		if e := m.selectedEnv(); e != nil {
			m.panel.open, m.panel.loading, m.panel.err = true, true, nil
			m.panelTunnelEnv = ""
			m.panel.title = "backups: " + e.Name
			w, h := m.panelViewportSize()
			m.panel.vp = viewport.New(w, h)
			m.armIdentity()
			return m, fetchBackupsCmd(*e)
		}
	case "x":
		if e := m.selectedEnv(); e != nil && m.live[e.Name] {
			return m, m.stopTunnel(e.Name)
		}
	case "d":
		m.doc, _ = doctor.Inspect()
		m.refreshLive()
		m.toast = "refreshed"
	}
	return m, nil
}

// stopTunnel SIGTERMs a tracked background tunnel by name. For tracked tunnels
// (ones this cockpit started) it signals the process directly and sets a toast;
// waitTunnel will fire tunnelExitedMsg when the process exits, which drops it
// from tracking. For live-but-untracked tunnels (a proxy this cockpit did not
// start) it hands off to `down`, which locates and kills the listener on the
// slot.
func (m *Model) stopTunnel(name string) tea.Cmd {
	if t := m.tunnels[name]; t != nil && t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Signal(syscall.SIGTERM)
		m.toast = "stopping tunnel: " + name
		return nil
	}
	// Live but untracked: hand off to `down`.
	return execSelf("down", name)
}

func (m *Model) copyConn(e *config.Env, p *config.Profile) {
	if p == nil {
		m.toast = "no profile — press p to add one"
		return
	}
	pw := ""
	if !e.IAMAuth {
		got, err := secret.Get(e.Name, p.Name)
		if err != nil {
			m.toast = "no stored password for " + p.Name
			return
		}
		pw = got
	}
	if err := clipboard.WriteAll(e.ConnString(*p, pw)); err != nil {
		m.toast = "clipboard unavailable (install wl-clipboard or xclip)"
		return
	}
	m.toast = "copied " + e.Name + "/" + p.Name + " connection string"
}

// connLines builds the connection-string header lines to seed the tunnel panel
// with on start (cockpit parity with `up`'s offerConnString). For each profile it
// emits one "connect (<profile>): <ConnString>" line; for non-IAM envs the
// password comes from the OS keyring via secret.Get. When the keyring lookup
// fails (no stored password yet) it emits "connect (<profile>): no stored
// password" instead so the panel is still useful.
func (m Model) connLines(e config.Env) []string {
	lines := make([]string, 0, len(e.Profiles))
	for _, p := range e.Profiles {
		if e.IAMAuth {
			lines = append(lines, "connect ("+p.Name+"): "+e.ConnString(p, ""))
			continue
		}
		pw, err := secret.Get(e.Name, p.Name)
		if err != nil {
			lines = append(lines, "connect ("+p.Name+"): no stored password")
			continue
		}
		lines = append(lines, "connect ("+p.Name+"): "+e.ConnString(p, pw))
	}
	return lines
}

// startBackgroundTunnel launches a tracked background proxy for the env and keeps
// the cockpit interactive, so several tunnels can be live at once. For confirm=true
// envs it is only reached after focusConfirm (the interactive prod gate) has
// validated the typed env name — it is never called directly on Enter for those
// envs. It auto-opens the streaming log panel and returns a batch of waitTunnel
// (emits tunnelExitedMsg on death → drops it from tracking) and readTunnelLine
// (drains the proxy's output, re-issued until EOF so the pipe never fills).
func (m Model) startBackgroundTunnel(e config.Env) (tea.Model, tea.Cmd) {
	if m.tunnels[e.Name] != nil {
		m.toast = "tunnel already live: " + e.Name
		return m, nil
	}
	// The proxy authenticates in its own right, so it must be armed with the
	// same identity as the gcloud calls — otherwise the tunnel would open under
	// the operator's own credentials regardless of what the pill says.
	m.armIdentity()
	cmd, reader, err := proxy.StartBackground(e)
	if err != nil {
		m.toast = "tunnel failed: " + err.Error()
		return m, nil
	}
	if m.tunnels == nil {
		m.tunnels = make(map[string]*tunnel)
	}
	t := &tunnel{cmd: cmd, reader: reader, buf: bufio.NewReader(reader)}
	// Seed the line buffer with connection strings before any proxy output
	// arrives, so the panel shows them immediately (and they persist on reopen).
	if len(e.Profiles) > 0 {
		t.lines = m.connLines(e)
	}
	m.tunnels[e.Name] = t
	m.refreshLive()
	m.openTunnelPanel(e.Name)
	m.toast = "tunnel up: " + e.Name
	return m, tea.Batch(waitTunnel(e.Name, cmd), readTunnelLine(e.Name, t.buf))
}

// openTunnelPanel shows the named env's streaming-log panel: it points
// panelTunnelEnv at the env, titles the panel, and fills the viewport with the
// lines captured so far (following the tail). Used both on tunnel start and when
// reopening a live env's log with Enter.
func (m *Model) openTunnelPanel(env string) {
	t := m.tunnels[env]
	if t == nil {
		return
	}
	m.panel.open, m.panel.loading, m.panel.err = true, false, nil
	m.panel.title = "tunnel: " + env
	m.panelTunnelEnv = env
	w, h := m.panelViewportSize()
	m.panel.vp = viewport.New(w, h)
	m.panel.setContent(strings.Join(t.lines, "\n"), w)
	m.panel.vp.GotoBottom()
}

// handleTunnelLog appends one streamed line to its env's ring-capped buffer,
// updates the viewport (following the tail) only when that env's panel is open,
// and re-issues the read loop unless the stream ended (msg.err != nil → EOF).
func (m Model) handleTunnelLog(msg tunnelLogMsg) (tea.Model, tea.Cmd) {
	t := m.tunnels[msg.env]
	if t == nil {
		return m, nil // tunnel already gone; stop the loop
	}
	if msg.line != "" {
		t.lines = append(t.lines, msg.line)
		if len(t.lines) > maxTunnelLines {
			t.lines = t.lines[len(t.lines)-maxTunnelLines:]
		}
		if m.panel.open && m.panelTunnelEnv == msg.env {
			w, _ := m.panelViewportSize()
			m.panel.setContent(strings.Join(t.lines, "\n"), w)
			m.panel.vp.GotoBottom()
		}
	}
	if msg.err != nil {
		return m, nil // EOF (or read error): the proxy exited; tunnelExitedMsg cleans up
	}
	return m, readTunnelLine(msg.env, t.buf)
}

// waitTunnel blocks on the proxy's exit and reports it back to the cockpit as a
// tunnelExitedMsg, so a tunnel dying on its own (or via SIGTERM from x/quit) is
// reflected in tracking and live state.
func waitTunnel(env string, cmd *exec.Cmd) tea.Cmd {
	return func() tea.Msg { return tunnelExitedMsg{env: env, err: cmd.Wait()} }
}

// readTunnelLine reads one line from the tunnel's persistent bufio.Reader off the
// Update loop and returns it as a tunnelLogMsg. handleTunnelLog re-issues it on
// each non-error message, so the proxy's output is drained continuously even when
// the panel is closed — otherwise the pipe fills and the proxy blocks on write.
// At EOF (the proxy closed its write end) err is set and the loop stops.
func readTunnelLine(env string, buf *bufio.Reader) tea.Cmd {
	return func() tea.Msg {
		line, err := buf.ReadString('\n')
		return tunnelLogMsg{env: env, line: strings.TrimRight(line, "\n"), err: err}
	}
}

// killAllTunnels SIGTERMs every tracked background tunnel. The cockpit runs the
// terminal in raw mode, so child proxies receive no signal on a normal quit; this
// makes the tunnels session-scoped — a clean exit never leaks a proxy.
//
// It is idempotent: signalling an already-dead process returns an error, which is
// discarded, so calling it twice (e.g. from both the keystroke path and the quit
// filter) is safe.
func (m *Model) killAllTunnels() {
	for _, t := range m.tunnels {
		if t != nil && t.cmd != nil && t.cmd.Process != nil {
			_ = t.cmd.Process.Signal(syscall.SIGTERM)
		}
	}
}

// QuitCleanupFilter is a tea.WithFilter hook that kills every tracked tunnel on
// any quit, including the ones the keystroke paths never see. Bubble Tea installs
// its own SIGINT/SIGTERM handler that injects InterruptMsg/QuitMsg and exits
// WITHOUT routing through Update/handleKey, so `kill <pid>` (SIGTERM) or an OS
// SIGINT would otherwise leak the tracked proxy (prod included). The filter runs
// on every message before Bubble Tea's QuitMsg/InterruptMsg short-circuit, so it
// catches both the keystroke quits and the signal-driven ones. The tunnels map is
// a reference type, so the value-copy model still signals the live processes.
//
// It returns the message unchanged. killAllTunnels is idempotent, so the
// belt-and-suspenders killAllTunnels calls in handleKey's q/ctrl+c paths remain
// safe alongside this filter.
//
// SIGKILL and SIGHUP (terminal close) can still orphan a tunnel — Bubble Tea
// cannot intercept those. That is acceptable: an orphan shows as ● live on the
// next launch and is cleanable via x or `gcp-tui down`. We deliberately do not
// use Pdeathsig (Go delivers it per-thread, which makes it fragile).
func QuitCleanupFilter(model tea.Model, msg tea.Msg) tea.Msg {
	switch msg.(type) {
	case tea.QuitMsg, tea.InterruptMsg:
		if m, ok := model.(Model); ok {
			m.killAllTunnels()
		}
	}
	return msg
}

// execSelf runs one of this binary's own subcommands (e.g. profile add, init) in
// the released terminal, then reloads config on return.
func execSelf(args ...string) tea.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = "gcp-tui"
	}
	return tea.ExecProcess(exec.Command(exe, args...), func(error) tea.Msg { return reloadMsg{} })
}

// refreshLive recomputes which envs show ● live. An env we track in m.tunnels
// counts as live immediately — without that, a just-started tunnel would flicker
// idle for the ~1s the proxy takes to authorize and bind the port, because the
// SlotBusy probe races the bind. SlotBusy still covers untracked listeners (a
// stale proxy or one this cockpit did not start).
func (m *Model) refreshLive() {
	m.live = make(map[string]bool, len(m.cfg.Envs))
	for _, e := range m.cfg.Envs {
		m.live[e.Name] = m.tunnels[e.Name] != nil || proxy.SlotBusy(e)
	}
}

func (m *Model) clampIdx() {
	m.envIdx = clamp(m.envIdx, 0, len(m.cfg.Envs)-1)
	m.profIdx = clamp(m.profIdx, 0, m.profCount()-1)
}

func (m Model) selectedEnv() *config.Env {
	if len(m.cfg.Envs) == 0 {
		return nil
	}
	return &m.cfg.Envs[clamp(m.envIdx, 0, len(m.cfg.Envs)-1)]
}

func (m Model) profCount() int {
	if e := m.selectedEnv(); e != nil {
		return len(e.Profiles)
	}
	return 0
}

func (m Model) selectedProfile() *config.Profile {
	e := m.selectedEnv()
	if e == nil || len(e.Profiles) == 0 {
		return nil
	}
	return &e.Profiles[clamp(m.profIdx, 0, len(e.Profiles)-1)]
}

// ── view ─────────────────────────────────────────────────────────────────

// paneLayout returns the cockpit's body geometry: the total widths of the left
// and right panes and the shared body height. Sizing the panel viewport and
// View() draw from this one source so they stay in lockstep.
func (m Model) paneLayout() (leftTotal, rightTotal, bodyH int) {
	leftTotal = 34
	if m.w < 96 {
		leftTotal = m.w / 3
	}
	leftTotal = clamp(leftTotal, 22, m.w-24)
	return leftTotal, m.w - leftTotal, m.h - 4
}

// panelViewportSize is the inner content size for the panel's viewport: the
// right pane minus its border+padding (4 cols, 2 rows) and minus the panel's
// own title+rule (2 rows).
func (m Model) panelViewportSize() (w, h int) {
	_, rightTotal, bodyH := m.paneLayout()
	return clamp(rightTotal-4, 1, rightTotal), clamp(bodyH-4, 1, bodyH)
}

func (m Model) View() string {
	if m.w < 64 || m.h < 16 {
		return "gcp-tui — enlarge the terminal (min 64×16)"
	}
	leftTotal, rightTotal, bodyH := m.paneLayout()

	leftBorder, rightBorder := line, line
	if m.focus == focusEnv {
		leftBorder = m.focusColor()
	} else {
		rightBorder = m.focusColor()
	}

	rightBody := m.renderInspector(rightTotal - 4)
	if m.focus == focusIdentity {
		rightBody = m.renderIdentityPicker(rightTotal - 4)
	}
	if m.panel.open {
		rightBorder = m.focusColor()
		rightBody = m.panel.renderPanel(rightTotal - 4)
	}

	left := pane(m.renderEnvList(leftTotal-4), leftTotal, bodyH, leftBorder)
	right := pane(rightBody, rightTotal, bodyH, rightBorder)
	body := lipgloss.JoinHorizontal(lipgloss.Top, left, right)

	return lipgloss.JoinVertical(lipgloss.Left, m.renderHeader(m.w), body, m.renderFooter(m.w))
}

func (m Model) focusColor() lipgloss.Color {
	if e := m.selectedEnv(); e != nil {
		return riskColor(*e)
	}
	return cool
}

func (m Model) renderHeader(width int) string {
	title := lipgloss.NewStyle().Foreground(cool).Bold(true).Render("gcp-tui")
	acct := m.doc.ActiveAccount
	if acct == "" {
		acct = "not logged in"
	}
	right := lipgloss.NewStyle().Foreground(muted).Render(acct) + "  " +
		statusPill("ADC", m.doc.HasADC && m.doc.ADCValid) + " " + statusPill("proxy", m.doc.ProxyInstalled)
	rule := lipgloss.NewStyle().Foreground(line).Render(strings.Repeat("─", width))
	// The identity pill sits on the title row, the most-looked-at line on the
	// screen: which credential the cockpit is acting with is the one thing that
	// should never require going looking.
	return fitRow(title+"  "+m.identityPill(), right, width) + "\n" + rule
}

func (m Model) renderEnvList(width int) string {
	title := lipgloss.NewStyle().Foreground(muted).Bold(true).Render("ENVIRONMENTS")
	if len(m.cfg.Envs) == 0 {
		empty := lipgloss.NewStyle().Foreground(muted).Render("none yet — press i to discover")
		return title + "\n\n" + empty
	}
	rows := make([]string, 0, len(m.cfg.Envs))
	for i, e := range m.cfg.Envs {
		risk := riskColor(e)
		gutter := "  "
		nameStyle := lipgloss.NewStyle().Foreground(ink)
		if i == m.envIdx {
			gutter = lipgloss.NewStyle().Foreground(risk).Render("▎ ")
			nameStyle = lipgloss.NewStyle().Foreground(risk).Bold(true)
		}
		var pill string
		if m.live[e.Name] {
			pill = lipgloss.NewStyle().Foreground(risk).Render("● live")
		} else {
			pill = lipgloss.NewStyle().Foreground(muted).Render("○ idle")
		}
		rows = append(rows, fitRow(gutter+nameStyle.Render(e.Name), pill, width))
	}
	return title + "\n\n" + strings.Join(rows, "\n")
}

func (m Model) renderInspector(width int) string {
	e := m.selectedEnv()
	if e == nil {
		return wrapBlock(lipgloss.NewStyle().Foreground(muted).Render("No environments.\nPress i to discover, or run `gcp-tui init`."), width)
	}
	risk := riskColor(*e)

	head := fitRow(lipgloss.NewStyle().Foreground(risk).Bold(true).Render(e.Name), riskTag(*e), width)
	rule := lipgloss.NewStyle().Foreground(line).Render(strings.Repeat("─", width))

	slotVal := lipgloss.NewStyle().Foreground(risk).Bold(true).Render("▸ " + e.Address + ":" + strconv.Itoa(e.Port))
	livePill := lipgloss.NewStyle().Foreground(muted).Render("○ idle")
	if m.live[e.Name] {
		livePill = lipgloss.NewStyle().Foreground(risk).Bold(true).Render("◍ LIVE")
	}
	slotLine := fitRow("  "+label("slot")+"  "+slotVal, livePill, width)
	instLine := kvLine(width, "inst", e.Instance)
	auth := "password"
	if e.IAMAuth {
		auth = "IAM"
	}
	authLine := kvLine(width, "auth", fmt.Sprintf("%s · %d profile(s)", auth, len(e.Profiles)))

	res := m.identityFor(e)
	idLine := kvLine(width, "  as", res.Label()+" · "+res.Explain())

	lines := []string{head, rule, "", slotLine, instLine, authLine, idLine, "", "  " + label("profiles")}
	if len(e.Profiles) == 0 {
		lines = append(lines, "    "+lipgloss.NewStyle().Foreground(muted).Render("none — press p to add"))
	}
	for i, p := range e.Profiles {
		marker := "  "
		ps := lipgloss.NewStyle().Foreground(ink)
		if m.focus == focusProfiles && i == m.profIdx {
			marker = lipgloss.NewStyle().Foreground(risk).Render("› ")
			ps = lipgloss.NewStyle().Foreground(risk).Bold(true)
		}
		lines = append(lines, "    "+marker+ps.Render(p.Name)+"  "+lipgloss.NewStyle().Foreground(muted).Render(p.User))
	}

	if m.focus == focusConfirm {
		warn := lipgloss.NewStyle().Foreground(hot).Bold(true).Render("⚠ OPEN PRODUCTION TUNNEL")
		prompt := lipgloss.NewStyle().Foreground(hot).Render(fmt.Sprintf("type %q to confirm: ", e.Name)) +
			lipgloss.NewStyle().Foreground(ink).Render(m.confirmInput+"▌")
		lines = append(lines, "", warn, wrapBlock(prompt, width))
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderFooter(width int) string {
	var help string
	switch {
	case m.panel.open && m.panelTunnelEnv != "":
		help = "↑↓ scroll · x stop tunnel · esc close · ctrl+c quit"
	case m.panel.open:
		help = "↑↓ scroll · esc/q close · ctrl+c quit"
	case m.focus == focusProfiles:
		help = "↑↓ profile · c/⏎ copy conn · ← back · q quit"
	case m.focus == focusConfirm:
		help = "type the env name · ⏎ confirm · esc cancel"
	case m.focus == focusIdentity:
		help = "↑↓ choose identity · ⏎ act as · esc cancel"
	default:
		help = "↑↓ move · ⏎ tunnel · L logs · D dbs · U users · I info · B backups\n" +
			lipgloss.NewStyle().Foreground(muted).Render("a act as · x stop · c copy · p profile · i discover · s pull · d doctor · q quit")
	}
	toast := " "
	if m.toast != "" {
		toast = lipgloss.NewStyle().Foreground(amber).Render(m.toast)
	}
	return toast + "\n" + lipgloss.NewStyle().Foreground(muted).Render(help)
}
