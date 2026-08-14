package proxy

import (
	"errors"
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
