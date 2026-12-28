package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalando/go-keyring"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/secret"
)

// writeConfigFixture points config.Load at a temp XDG dir holding one protected
// (prod, confirm=true) and one non-prod (staging) environment, so handlers that
// call config.Load resolve real environments without reading the developer's own
// config or touching any cloud.
func writeConfigFixture(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := &config.Config{Envs: []config.Env{
		{
			Name: "staging", Project: "p", Instance: "p:r:staging",
			Address: "127.0.0.2", Port: 15433, Confirm: false,
			Profiles: []config.Profile{{Name: "app", User: "app", DBName: "db", SSLMode: "disable"}},
		},
		{
			Name: "prod", Project: "q", Instance: "q:r:prod",
			Address: "127.0.0.3", Port: 15434, Confirm: true,
			Profiles: []config.Profile{{Name: "app", User: "app", DBName: "db", SSLMode: "disable"}},
		},
	}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save fixture config: %v", err)
	}
}

// connectTestClient starts the real server over an in-memory transport and
// returns a connected client session, cleaned up when the test ends.
func connectTestClient(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	clientT, serverT := mcp.NewInMemoryTransports()
	go func() { _ = newServer().Run(ctx, serverT) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// resultText joins the text content of a tool result. For a tool error the
// handler's message is packed here; for a structured-output read it is the JSON
// rendering of the output.
func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// TestWriteGateRefusalsOverCallTool is the safety-critical end-to-end check: the
// write-gate refusal must survive a real tools/call round trip — argument
// decode, handler dispatch, and result packing — and surface as an in-band tool
// error, not slip through as a successful write. It complements the unit-level
// TestAuthorizeMCPMatrix by proving the refusal travels through the protocol.
// Every refusal returns before any gcloud exec, so this needs no cloud access.
func TestWriteGateRefusalsOverCallTool(t *testing.T) {
	writeConfigFixture(t)
	session := connectTestClient(t)
	ctx := context.Background()

	cases := []struct {
		name     string
		tool     string
		args     map[string]any
		wantText string
	}{
		{"backups_create prod refused", "backups_create",
			map[string]any{"env": "prod"}, "protected"},
		// THE INVARIANT: authorize=true must not unlock a protected environment.
		{"backups_create prod refused even with authorize", "backups_create",
			map[string]any{"env": "prod", "authorize": true}, "protected"},
		{"secrets_set prod refused even with authorize", "secrets_set",
			map[string]any{"env": "prod", "name": "x", "value": "y", "authorize": true}, "protected"},
		{"backups_create non-prod needs authorize", "backups_create",
			map[string]any{"env": "staging"}, "authorize=true"},
		{"secrets_set non-prod needs authorize", "secrets_set",
			map[string]any{"env": "staging", "name": "x", "value": "y"}, "authorize=true"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatalf("got a protocol error, want an in-band tool error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("%s: expected a refusal (IsError), got success: %s", c.tool, resultText(res))
			}
			if got := resultText(res); !strings.Contains(got, c.wantText) {
				t.Fatalf("%s: refusal %q does not mention %q", c.tool, got, c.wantText)
			}
		})
	}
}

// TestListEnvironmentsOverCallTool proves the read path is wired end-to-end: a
// tools/call reaches the handler, the empty input decodes, and the typed output
// is returned and rendered as content. list_environments reads only the config,
// so it needs no cloud access.
func TestListEnvironmentsOverCallTool(t *testing.T) {
	writeConfigFixture(t)
	session := connectTestClient(t)

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_environments"})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_environments errored: %s", resultText(res))
	}
	text := resultText(res)
	for _, want := range []string{"staging", "prod"} {
		if !strings.Contains(text, want) {
			t.Errorf("result missing env %q; got: %s", want, text)
		}
	}
}

// writeReadOnlyIdentityFixture is writeConfigFixture plus a read-only identity
// bound as the config-wide default, i.e. the configuration an operator sets up
// precisely so an agent driving this server cannot write anywhere.
func writeReadOnlyIdentityFixture(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := &config.Config{
		DefaultIdentity: "readonly",
		Identities: []config.Identity{
			{Name: "readonly", ServiceAccount: "cli-readonly@p.iam.gserviceaccount.com", ReadOnly: true},
		},
		Envs: []config.Env{
			{Name: "staging", Project: "p", Instance: "p:r:staging", Address: "127.0.0.2", Port: 15433},
			{Name: "prod", Project: "q", Instance: "q:r:prod", Address: "127.0.0.3", Port: 15434, Confirm: true},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save fixture config: %v", err)
	}
}

// A read-only identity must refuse writes to a NON-protected environment too —
// the case the prod gate alone does not cover, and the one that matters for an
// agent working against staging. authorize=true is the agent asserting intent,
// not permission, so it must not unlock this either.
func TestReadOnlyIdentityRefusesNonProdWritesOverCallTool(t *testing.T) {
	writeReadOnlyIdentityFixture(t)
	session := connectTestClient(t)
	ctx := context.Background()

	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"backups_create staging", "backups_create",
			map[string]any{"env": "staging", "authorize": true}},
		{"secrets_set staging", "secrets_set",
			map[string]any{"env": "staging", "name": "x", "value": "y", "authorize": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatalf("got a protocol error, want an in-band tool error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("%s: a read-only identity must refuse the write, got success: %s", c.tool, resultText(res))
			}
			if got := resultText(res); !strings.Contains(got, "read-only") {
				t.Fatalf("%s: refusal %q does not name the read-only identity as the cause", c.tool, got)
			}
		})
	}
}

// The agent must be able to see which credential its calls run as; otherwise it
// cannot report honestly on what it can and cannot do.
func TestListEnvironmentsReportsTheIdentity(t *testing.T) {
	writeReadOnlyIdentityFixture(t)
	session := connectTestClient(t)

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_environments"})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_environments errored: %s", resultText(res))
	}
	text := resultText(res)
	for _, want := range []string{"cli-readonly@p.iam.gserviceaccount.com", "read_only"} {
		if !strings.Contains(text, want) {
			t.Errorf("result should report the active identity (%q); got: %s", want, text)
		}
	}
}

// A read-only identity restricts writes only. Reads are the whole reason to run
// one, so the read path must not start refusing.
func TestReadOnlyIdentityDoesNotBlockReads(t *testing.T) {
	writeReadOnlyIdentityFixture(t)
	session := connectTestClient(t)

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "connection_string",
		Arguments: map[string]any{"env": "staging"},
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	// staging has no profiles in this fixture, so the handler errors on that —
	// but it must not be the gate refusing.
	if res.IsError && strings.Contains(resultText(res), "read-only") {
		t.Fatalf("a read-only identity must not block a read: %s", resultText(res))
	}
}

// A password login is not limited by the environment's role, so no argument may
// hand one to an agent.
func TestConnectionStringNeverCarriesThePassword(t *testing.T) {
	keyring.MockInit()
	writeConfigFixture(t)
	if err := secret.Set("prod", "app", "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	session := connectTestClient(t)
	for _, args := range []map[string]any{
		{"env": "prod"},
		{"env": "prod", "include_password": true},
	} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "connection_string", Arguments: args})
		if err == nil && strings.Contains(resultText(res), "s3cret-value") {
			t.Errorf("%v returned the stored password", args)
		}
	}
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "connection_string", Arguments: map[string]any{"env": "prod"}})
	if err != nil || res.IsError || !strings.Contains(resultText(res), "127.0.0.3:15434/db") {
		t.Fatalf("the string itself should still work: %v %v", err, res)
	}
}
