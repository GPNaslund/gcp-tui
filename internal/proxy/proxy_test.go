package proxy

import (
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// TestStartDryRun locks in the safety guard: under --dry-run, Start must return
// ErrDryRun without launching the proxy. The guard returns before SlotBusy and
// cmd.Start, so this never touches the network or spawns cloud-sql-proxy.
func TestStartDryRun(t *testing.T) {
	run.DryRun = true
	t.Cleanup(func() { run.DryRun = false })

	e := config.Env{Name: "test", Address: "127.0.0.99", Port: 1, Instance: "p:r:i"}
	if err := Start(e); !errors.Is(err, run.ErrDryRun) {
		t.Fatalf("Start under dry-run = %v; want ErrDryRun", err)
	}
}

func TestParsePIDs(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []int
	}{
		{
			name: "multi",
			in:   "123\n456\n",
			want: []int{123, 456},
		},
		{
			name: "single",
			in:   "789",
			want: []int{789},
		},
		{
			name: "empty string",
			in:   "",
			want: nil,
		},
		{
			name: "whitespace only",
			in:   "  \n  \n",
			want: nil,
		},
		{
			name: "leading and trailing whitespace on pid lines",
			in:   "  123  \n  456  \n",
			want: []int{123, 456},
		},
		{
			name: "skip non-numeric lines",
			in:   "123\nnot-a-pid\n456\n",
			want: []int{123, 456},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parsePIDs(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parsePIDs(%q) = %v; want %v", tc.in, got, tc.want)
			}
		})
	}
}

// The proxy authenticates with ADC in its own right, so an active identity must
// reach its argv too. Without this the gcloud calls would be impersonated while
// the tunnel itself quietly opened as the operator — and for an iam_auth
// environment the database session would be the wrong identity entirely.
func TestCommandCarriesTheActiveIdentity(t *testing.T) {
	orig := run.Impersonate
	t.Cleanup(func() { run.Impersonate = orig })

	e := config.Env{Name: "staging", Address: "127.0.0.2", Port: 15433, Instance: "p:r:i"}

	run.Impersonate = ""
	if args := strings.Join(Command(e).Args, " "); strings.Contains(args, "impersonate") {
		t.Errorf("no identity active, but the proxy argv carries one: %s", args)
	}

	run.Impersonate = "cli-readonly@p.iam.gserviceaccount.com"
	args := strings.Join(Command(e).Args, " ")
	if !strings.Contains(args, "--impersonate-service-account cli-readonly@p.iam.gserviceaccount.com") {
		t.Errorf("the proxy argv must carry the active identity, got: %s", args)
	}
	// The instance must stay the trailing positional argument.
	if got := Command(e).Args[len(Command(e).Args)-1]; got != "p:r:i" {
		t.Errorf("instance must remain the last argument, got %q", got)
	}
}

// "As yourself" is spelled with an internal marker for gcloud's sake. It must
// never reach the proxy, which would reject it as an account name.
func TestCommandRunsAsYouWithoutTheMarker(t *testing.T) {
	orig := run.Impersonate
	t.Cleanup(func() { run.Impersonate = orig })
	run.Impersonate = run.NoImpersonation

	if args := strings.Join(Command(config.Env{Instance: "p:r:i"}).Args, " "); strings.Contains(args, "impersonate") {
		t.Errorf("proxy argv carries an impersonation flag: %q", args)
	}
}

func TestProfileAuth(t *testing.T) {
	e := config.Env{Name: "prod", Address: "127.0.0.3", Port: 15434, Instance: "p:r:i"}
	reader := config.Profile{Name: "reader", User: "ro@p.iam", DBName: "app", IAMAuth: true}
	writer := config.Profile{Name: "writer", User: "app", DBName: "app"}
	const flag = "--auto-iam-authn"

	if args := strings.Join(Command(e.ForProfile(reader)).Args, " "); !strings.Contains(args, flag) {
		t.Errorf("IAM profile: no %s in %s", flag, args)
	}
	if args := strings.Join(Command(e.ForProfile(writer)).Args, " "); strings.Contains(args, flag) {
		t.Errorf("password profile got %s: %s", flag, args)
	}
	if e.IAMAuth {
		t.Error("ForProfile changed the environment it was called on")
	}
	e.IAMAuth = true
	if args := strings.Join(Command(e.ForProfile(writer)).Args, " "); !strings.Contains(args, flag) {
		t.Errorf("environment-wide iam_auth no longer applies to its profiles: %s", args)
	}
}

func TestFreeSlot(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	e := config.Env{Name: "prod", Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}

	got, err := FreeSlot(e, []config.Env{e})
	if err != nil {
		t.Fatal(err)
	}
	if got.Address != e.Address || got.Port == e.Port || got.Port == 0 {
		t.Errorf("busy slot %s:%d gave %s:%d", e.Address, e.Port, got.Address, got.Port)
	}

	_ = ln.Close()
	if got, err = FreeSlot(e, nil); err != nil || got.Port != e.Port {
		t.Errorf("free reserved port not used: got %d, err %v", got.Port, err)
	}
}

func TestFreeSlotNeverBorrowsAReservedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	e := config.Env{Name: "prod", Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
	var all []config.Env
	for port := 1; port <= 65535; port++ {
		all = append(all, config.Env{Address: e.Address, Port: port})
	}
	if got, err := FreeSlot(e, all); err == nil {
		t.Errorf("every port is reserved, yet it gave %d", got.Port)
	}
}

func TestReservedIsPerAddress(t *testing.T) {
	envs := []config.Env{{Address: "127.0.0.2", Port: 42042}}
	if !reserved("127.0.0.2", 42042, envs) {
		t.Error("another environment's slot counts as free")
	}
	if reserved("127.0.0.3", 42042, envs) {
		t.Error("the same port on another address counts as taken")
	}
}
