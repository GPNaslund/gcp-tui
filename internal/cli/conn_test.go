package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/secret"
)

func TestConnPasswordNeedsATerminalWhenProtected(t *testing.T) {
	keyring.MockInit()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	profiles := []config.Profile{{Name: "app", User: "app", DBName: "db"}}
	cfg := &config.Config{Envs: []config.Env{
		{Name: "prod", Address: "127.0.0.3", Port: 15434, Instance: "p:r:prod", Confirm: true, Profiles: profiles},
		{Name: "staging", Address: "127.0.0.2", Port: 15433, Instance: "p:r:staging", Profiles: profiles},
	}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"prod", "staging"} {
		if err := secret.Set(env, "app", "s3cret-value"); err != nil {
			t.Fatal(err)
		}
	}
	origOut, origCopy, origBanner := out, copyText, bannerOut
	t.Cleanup(func() { out, copyText, bannerOut = origOut, origCopy, origBanner })
	bannerOut = devNull(t)

	for _, tt := range []struct {
		name, env    string
		tty, yes     bool
		wantPassword bool
	}{
		{"protected, terminal", "prod", true, false, true},
		{"protected, no terminal", "prod", false, false, false},
		{"protected, no terminal, --yes", "prod", false, true, false},
		{"open, no terminal", "staging", false, false, true},
	} {
		for _, doCopy := range []bool{false, true} {
			stubGate(t, tt.tty, tt.yes, false)
			var printed bytes.Buffer
			copied := ""
			out = &printed
			copyText = func(s string) error { copied = s; return nil }

			if err := printConn(tt.env, "app", doCopy); err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
			got := printed.String()
			if doCopy {
				if strings.Contains(got, "s3cret-value") {
					t.Errorf("%s: --copy printed the password", tt.name)
				}
				got = copied
			}
			if !strings.Contains(got, "/db") {
				t.Errorf("%s, copy=%v: no connection string in %q", tt.name, doCopy, got)
			}
			if has := strings.Contains(got, "s3cret-value"); has != tt.wantPassword {
				t.Errorf("%s, copy=%v: password given = %v, want %v", tt.name, doCopy, has, tt.wantPassword)
			}
		}
	}
}
