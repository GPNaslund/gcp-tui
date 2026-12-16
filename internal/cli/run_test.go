package cli

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/proxy/proxytest"
	"github.com/gpnaslund/gcp-tui/internal/run"
	"github.com/gpnaslund/gcp-tui/internal/secret"
)

func TestMain(m *testing.M) {
	proxytest.Main()
	os.Exit(m.Run())
}

// runFixture declares a protected and an open environment, plus a script that
// writes its arguments and environment to out.
type runFixture struct {
	cfg     *config.Config
	out     string
	started func() string // the proxy's arguments, "" if it never started
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	origAuth, origBanner, origImp, origActive, origID := ensureAuth, bannerOut, run.Impersonate, activeIdentity, flagIdentity
	t.Cleanup(func() {
		ensureAuth, bannerOut, run.Impersonate, activeIdentity, flagIdentity = origAuth, origBanner, origImp, origActive, origID
		run.DryRun, flagDryRun = false, false
	})
	ensureAuth = func() error { return nil }
	bannerOut = devNull(t)
	keyring.MockInit()
	stubGate(t, true, false, false)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	f := &runFixture{started: proxytest.Install(t, "ok"), out: filepath.Join(t.TempDir(), "out")}
	dump := []string{"sh", "-c", `{ echo "args=$*"; env; } > "$0"`, f.out}
	f.cfg = &config.Config{
		Identities: []config.Identity{{Name: "ro", ServiceAccount: "ro@p.iam.gserviceaccount.com", ReadOnly: true}},
		Envs: []config.Env{
			{
				Name: "prod", Address: "127.0.0.1", Port: proxytest.FreePort(t, "127.0.0.1"), Instance: "p:r:prod", Confirm: true, Identity: "ro",
				Profiles: []config.Profile{
					{Name: "reader", User: "ro@p.iam", DBName: "app", IAMAuth: true},
					{Name: "writer", User: "app", DBName: "app"},
				},
			},
			{
				Name: "staging", Address: "127.0.0.1", Port: proxytest.FreePort(t, "127.0.0.1"), Instance: "p:r:staging", Identity: "ro",
				Profiles: []config.Profile{{Name: "app", User: "app", DBName: "app"}},
			},
		},
		Scripts: []config.Script{{
			Name: "report", Command: dump, Env: "prod", Profile: "reader", URLEnv: "REPORT_DB_URL",
			Vars: map[string]string{"REPORT_API_URL": "https://api.example.com"},
		}},
	}
	f.save(t)
	return f
}

func (f *runFixture) save(t *testing.T) {
	t.Helper()
	if err := f.cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

func (f *runFixture) run(args ...string) error {
	root := newRoot()
	root.SetArgs(append([]string{"run"}, args...))
	return root.Execute()
}

// seen returns the lines the script recorded.
func (f *runFixture) seen(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatalf("the script did not run: %v", err)
	}
	return strings.Split(string(b), "\n")
}

func has(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func (f *runFixture) refused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error %v, want one containing %q", err, want)
	}
	if got := f.started(); got != "" {
		t.Errorf("a tunnel was started: %s", got)
	}
}

func TestRunNamed(t *testing.T) {
	f := newRunFixture(t)
	// --dry-run and --yes belong to the script here, not to gcp-tui.
	if err := f.run("report", "prod", "--file", "ids.txt", "--dry-run", "--yes"); err != nil {
		t.Fatal(err)
	}
	seen := f.seen(t)
	port := strconv.Itoa(f.cfg.Envs[0].Port)
	for _, want := range []string{
		"args=prod --file ids.txt --dry-run --yes",
		"REPORT_DB_URL=postgresql://ro%40p.iam@127.0.0.1:" + port + "/app?sslmode=disable",
		"REPORT_API_URL=https://api.example.com",
	} {
		if !has(seen, want) {
			t.Errorf("the script did not get %q", want)
		}
	}
	for _, v := range []string{"REPORT_DB_URL", "REPORT_API_URL"} {
		if _, ok := os.LookupEnv(v); ok {
			t.Errorf("%s leaked into the calling process", v)
		}
	}
	if args := f.started(); !strings.Contains(args, "--auto-iam-authn") || !strings.Contains(args, "ro@p.iam.gserviceaccount.com") {
		t.Errorf("proxy arguments: %s", args)
	}
}

func TestRunDirect(t *testing.T) {
	f := newRunFixture(t)
	if err := secret.Set("staging", "app", "p@ss"); err != nil {
		t.Fatal(err)
	}
	script := f.cfg.Scripts[0].Command
	if err := f.run(append([]string{"staging", "--url-env", "MY_URL", "--", script[0], script[1], script[2], script[3]}, "--flag")...); err != nil {
		t.Fatal(err)
	}
	seen := f.seen(t)
	port := strconv.Itoa(f.cfg.Envs[1].Port)
	if !has(seen, "args=--flag") || !has(seen, "MY_URL=postgresql://app:p%40ss@127.0.0.1:"+port+"/app?sslmode=disable") {
		t.Errorf("the command got: %v", seen)
	}
	if args := f.started(); strings.Contains(args, "--auto-iam-authn") || strings.Contains(args, "p@ss") {
		t.Errorf("proxy arguments: %s", args)
	}
}

func TestRunExitCodePassedOn(t *testing.T) {
	f := newRunFixture(t)
	f.cfg.Scripts[0].Command = []string{"sh", "-c", "exit 3"}
	f.save(t)
	var exit ExitCodeError
	if err := f.run("report"); !errors.As(err, &exit) || exit.Code != 3 {
		t.Errorf("got %v, want exit code 3", err)
	}
}

func TestRunPortBusy(t *testing.T) {
	f := newRunFixture(t)
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.cfg.Envs[0].Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := f.run("report"); err != nil {
		t.Fatal(err)
	}
	for _, l := range f.seen(t) {
		if strings.HasPrefix(l, "REPORT_DB_URL=") {
			if !strings.Contains(l, "@127.0.0.1:") || strings.Contains(l, ":"+strconv.Itoa(f.cfg.Envs[0].Port)+"/") {
				t.Errorf("the script was pointed at %s", l)
			}
			return
		}
	}
	t.Error("the script got no URL")
}

func TestRunNeedsTTY(t *testing.T) {
	f := newRunFixture(t)
	stubGate(t, false, true, true)
	root := newRoot()
	root.SetArgs([]string{"--yes", "run", "report"})
	f.refused(t, root.Execute(), "without an interactive terminal")
}

func TestRunProdPassword(t *testing.T) {
	f := newRunFixture(t)
	stubGate(t, true, false, true)
	if err := secret.Set("prod", "writer", "hunter2"); err != nil {
		t.Fatal(err)
	}
	err := f.run("prod", "--profile", "writer", "--", "true")
	f.refused(t, err, "no safe place to keep one yet")
	if strings.Contains(err.Error(), "hunter2") {
		t.Error("the message shows the password")
	}
}

// IAM login is only as safe as the identity behind it. Without a read-only one,
// prod still asks for its name to be typed.
func TestRunProdWritableIdentityAsks(t *testing.T) {
	f := newRunFixture(t)
	f.cfg.Identities[0].ReadOnly = false
	f.save(t)
	f.refused(t, f.run("report"), "confirmation did not match")
}

func TestRunRefusals(t *testing.T) {
	f := newRunFixture(t)
	f.cfg.Scripts = append(f.cfg.Scripts,
		config.Script{Name: "staging", Command: []string{"true"}, Env: "staging"},
		config.Script{Name: "needs-token", Command: []string{"true"}, Env: "prod", Profile: "reader", Secrets: []string{"TOKEN"}},
		config.Script{Name: "lost", Command: []string{"true"}, Env: "nowhere"},
	)
	f.save(t)
	f.refused(t, f.run("staging"), "both a script and an environment")
	f.refused(t, f.run("needs-token"), "TOKEN")
	f.refused(t, f.run("lost"), "unknown environment")
	f.refused(t, f.run("typo"), "no script or environment")
	f.refused(t, f.run("prod", "true"), "after --")
	f.refused(t, f.run("--profile", "writer", "report"), "from the config")
}

func TestRunDryRun(t *testing.T) {
	f := newRunFixture(t)
	var printed strings.Builder
	orig := out
	t.Cleanup(func() { out = orig })
	out = &printed
	root := newRoot()
	root.SetArgs([]string{"--dry-run", "run", "report"})
	f.refused(t, root.Execute(), "dry run")
	if !strings.Contains(printed.String(), "cloud-sql-proxy --address") {
		t.Errorf("dry run printed %q", printed.String())
	}
}

func TestRunHonoursIdentityFlag(t *testing.T) {
	f := newRunFixture(t)
	flagIdentity = identity.Unset
	stubGate(t, true, false, true)
	if err := f.run("prod", "--profile", "reader", "--identity=", "--", "true"); err != nil {
		t.Fatal(err)
	}
	if args := f.started(); strings.Contains(args, "impersonate") {
		t.Errorf("--identity= still impersonates: %s", args)
	}
}
