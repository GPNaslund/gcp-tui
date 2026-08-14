<div align="center">

# gcp-tui

**Your whole Cloud SQL workflow, in one cockpit.**

A safe, transparent launcher for the [Cloud SQL Auth Proxy](https://cloud.google.com/sql/docs/postgres/sql-proxy) across multiple GCP environments — an interactive TUI, an agent-friendly CLI, and an [MCP](https://modelcontextprotocol.io) server where **prod is structurally unwritable**.

[![Release](https://img.shields.io/github/v/release/GPNaslund/gcp-tui?style=flat-square&color=7E9CD8)](https://github.com/GPNaslund/gcp-tui/releases)
&nbsp;![Go](https://img.shields.io/github/go-mod/go-version/GPNaslund/gcp-tui?style=flat-square&color=7AA89F&logo=go&logoColor=white)
&nbsp;![MCP server](https://img.shields.io/badge/MCP-server-957FB8?style=flat-square)
&nbsp;[![License: MIT](https://img.shields.io/badge/license-MIT-DCD7BA?style=flat-square)](LICENSE)

[Install](#install) · [The cockpit](#the-cockpit) · [Agent-friendly](#agent-friendly) · [MCP server](#mcp-server) · [Safety model](#safety-model) · [AGENTS.md](AGENTS.md)

![gcp-tui — the cockpit and CLI in action](docs/demo.gif)

</div>

It exists to kill two recurring problems when you query staging/prod databases from a laptop:

1. **"Which environment am I on?"** — every environment binds to a *distinct reserved loopback slot* (`127.0.0.2:15433`, `127.0.0.3:15434`, …), so a connection string structurally encodes its environment. Prod can never be mistaken for localhost.
2. **Auth friction** — it checks the two credential systems gcloud uses (your user login *and* Application Default Credentials, which the proxy actually needs), validates that neither has expired, and offers to run the right `gcloud auth` flow when one is missing.

Every external command it runs is printed before it runs. Nothing it does to your gcloud or Cloud SQL state is hidden.

## Install

```sh
go install github.com/gpnaslund/gcp-tui@latest
```

Requires the [`gcloud` CLI](https://cloud.google.com/sdk/docs/install) and [`cloud-sql-proxy`](https://cloud.google.com/sql/docs/postgres/sql-proxy#install) on your `PATH`.

## Usage

```sh
gcp-tui                       # launch the interactive TUI cockpit
gcp-tui doctor                # check prerequisites + auth, fix what's missing
gcp-tui status                # one-shot snapshot of auth, tools, and environments
gcp-tui init                  # discover Cloud SQL instances via gcloud, add them
gcp-tui list                  # show configured environments
gcp-tui up staging            # start the proxy for an environment (foreground)
gcp-tui down staging          # kill a stale listener on the environment's slot
gcp-tui logs staging          # tail Cloud Logging for the environment's instance
gcp-tui sql databases staging # list databases / users / describe the instance
gcp-tui backups list staging  # list (and, gated, create) on-demand backups
gcp-tui identity setup        # create a read-only service account to run as
gcp-tui mcp                   # run the MCP server (stdio) for an agent to drive
```

## The cockpit

Run with no arguments to open the **TUI** — a two-pane cockpit (environments ↔ connection profiles) over the same core the CLI uses. The left pane lists environments with a live/idle slot pill; the right pane inspects the selected one (slot, instance, auth mode, profiles).

It's built to keep you working without leaving the screen:

- **Background tunnels.** `⏎` on an environment starts a *tracked background proxy* and auto-opens a **streaming log panel** seeded with the environment's connection string(s). The cockpit stays interactive, so several tunnels can be live at once. `x` stops the selected (or panelled) tunnel. Tunnels are **session-scoped**: every one this cockpit started is killed on quit, so a normal exit never leaks a proxy.
- **In-cockpit read panels** (async, non-blocking) on the selected environment: `L` logs · `D` databases · `U` users · `I` instance describe · `B` backups.
- **Prod gate.** Starting a tunnel for a `confirm = true` environment requires typing the environment name first — the cockpit equivalent of the CLI write gate. No tunnel runs for a protected env until the typed name matches.
- **Identity pill + `a` ("act as").** The header always shows which service account the cockpit is running as — teal when read-only, amber `▲ YOU — FULL ACCESS` when it's your own account. `a` opens a picker to switch for the session.
- **Quick actions:** `c` copy a profile's connection string · `p` add a profile · `i` discover instances · `s` pull secrets · `d` re-run doctor. `tab`/`→` focuses the profile list (`⏎`/`c` copies there); `q` or `ctrl+c` quits.

The footer always shows the keys available in the current context.

## Commands

Beyond the proxy-control basics (`up`/`down`/`conn`/`profile`/`secrets`), the CLI exposes read surfaces over each environment's instance:

- **`status`** — a one-shot snapshot: the active gcloud account, whether ADC is present and valid, which tools are installed (`gcloud`/`cloud-sql-proxy`/`psql`), and the environment→slot map.
- **`logs <env>`** — `gcloud logging read` scoped to the environment's Cloud SQL instance, bounded by default. Flags: `--since` (gcloud freshness, default `1h`), `--severity` (e.g. `ERROR`), `--grep`, `--limit` (default `50`).
- **`sql databases|users|describe <env>`** — list databases, list users, or describe the instance (version, region, state, tier, availability, disk, backup config, IPs).
- **`backups list <env>`** — list automated and on-demand backups. **`backups create <env>`** takes an on-demand backup (a gated write — see below). There is deliberately **no restore**.

## Agent-friendly

The CLI is built so a non-interactive caller (a script, CI, or an LLM agent) can read freely and is *structurally* prevented from mutating production:

- **`--json`** — every read command (`status`, `logs`, `sql …`, `backups list`) emits machine-readable JSON instead of the human table.
- **`--dry-run`** — prints the exact `gcloud` command(s) that *would* run and exits without executing anything. Use it to see precisely what a command will do.
- **Non-interactive write gate** — reads are always allowed. Non-prod writes (e.g. `backups create`, `secrets set`) need `--yes` when there's no interactive terminal. For `confirm = true` (prod) environments the write is **refused outright without an interactive TTY — and `--yes` never authorizes prod**. The only path to a prod write is a human typing the environment name at a real terminal, so an agent cannot mutate prod no matter what flags it passes.

These flags are also the foundation the MCP server is built on (below).

## MCP server

`gcp-tui mcp` runs a [Model Context Protocol](https://modelcontextprotocol.io) server over stdio, exposing the same environment-scoped operations as typed tools so an agent can drive them directly — no shelling out, no parsing tables.

It is **headless by construction, and that is the safety mechanism**: an MCP server speaks JSON-RPC over stdio, so it has no interactive terminal. The write gate therefore refuses *every* write to a `confirm = true` (prod) environment — the exact invariant the CLI enforces, now holding for free. An agent can read any environment but can never mutate prod.

- **Reads** (always allowed): `status`, `list_environments`, `sql_databases`, `sql_users`, `sql_describe`, `logs`, `backups_list`, `secrets_list`, `connection_string`.
- **Gated writes**: `backups_create`, `secrets_set`. A protected environment is refused outright; a non-prod write additionally requires `authorize: true` on the call (the MCP equivalent of `--yes`).
- **No secret exfiltration by default**: `secrets_list` returns names only (no values), and `connection_string` omits the stored password unless you pass `include_password: true`.
- **Impersonated, not chosen**: each environment's identity is resolved from your config. `status` and `list_environments` report it (`identity`, `service_account`, `read_only`) so the agent knows what it's running as, but no tool takes an identity argument — it can't escalate by asking.

Point an MCP client at it (for example, in a Claude Code / Claude Desktop config):

```json
{
  "mcpServers": {
    "gcp-tui": { "command": "gcp-tui", "args": ["mcp"] }
  }
}
```

## Service-account impersonation

Everything above is *this tool's* own gate. It only binds code paths gcp-tui
wrote — which is fine for a human, and not enough to hand an agent. **Impersonation
is the second wall, and the only one GCP itself enforces:** gcp-tui runs its `gcloud`
calls (and the proxy) as a low-privilege service account instead of your own account,
so a viewer-only identity *cannot* mutate anything, no matter what gets past the gate.

```sh
gcp-tui identity setup                # create the SA, grant it viewer roles, let you impersonate it
gcp-tui identity list --check         # what's configured, and whether it actually works
gcp-tui identity show prod            # which identity this env runs as, and why
gcp-tui --identity admin backups create staging --yes
gcp-tui --identity= sql databases staging   # deliberately run as yourself
```

> **Setting this up with an AI?** Point it at **[AGENTS.md](AGENTS.md)** — a step-by-step
> runbook for installing, authenticating, declaring environments, and creating the read-only
> identity, plus the rules an agent should follow when driving the tool over MCP.

`identity setup` is a guided flow: pick a project, name the account, choose the roles
(`cloudsql.viewer` + `logging.viewer` + `secretmanager.viewer` by default, or the broader
`roles/viewer`), then it **prints every gcloud command before running it** and asks you to
type the project ID. It creates the service account, grants it the roles, grants your own
account `roles/iam.serviceAccountTokenCreator` on it, verifies the impersonation works, and
writes the `[[identity]]` block into your config.

**Which identity applies** — first rule that matches wins:

1. `--identity <name>` on the command line, or `a` ("act as") in the cockpit
2. the environment's own `identity = "..."` binding
3. the config-wide `default_identity`
4. none — your own gcloud credentials

A name that isn't declared is an error, never a silent fall-through to the next rule: a
typo'd `--identity` must not quietly hand you your own admin access back.

**It is always visible.** The cockpit header carries the active identity as a pill —
teal when it's read-only, **amber `▲ YOU — FULL ACCESS`** when it isn't, because
unimpersonated is the state worth noticing. On the CLI every command prints one
`acting as …` line to stderr, and the impersonation flag appears in the echoed `gcloud`
command itself.

**A `readonly = true` identity also hardens the local gate.** While one is active,
`backups create` and `secrets set` are refused before the call is made — `--yes` and
the MCP `authorize=true` do not apply — so an agent gets a message naming the cause
instead of an opaque `PERMISSION_DENIED`. Opening a *tunnel* is deliberately still
allowed: it mutates nothing, and reading prod data safely is the entire point.

Over MCP the identity is resolved server-side from your config. **No tool accepts an
identity argument** — an agent can see what it's running as via `status` and
`list_environments`, but can never choose it.

## Config

Declared in `~/.config/gcp-tui/config.toml` (XDG-aware):

```toml
default_identity = "readonly"   # applies to any env that doesn't bind its own

[[identity]]
name            = "readonly"
service_account = "gcp-tui-readonly@my-staging-project.iam.gserviceaccount.com"
readonly        = true          # gcp-tui refuses writes while this is active
description     = "viewer only — safe to hand to an agent"

[[env]]
name     = "staging"
project  = "my-staging-project"
instance = "my-staging-project:europe-north2:my-staging-db"
address  = "127.0.0.2"
port     = 15433
iam_auth = false
confirm  = false

[[env]]
name     = "prod"
project  = "my-prod-project"
instance = "my-prod-project:europe-north2:my-prod-db"
address  = "127.0.0.3"
port     = 15434
iam_auth = false
confirm  = true     # require typing "prod" before a tunnel starts or a write runs
```

`init` queries gcloud for your projects and their Cloud SQL instances, auto-assigns the next free reserved slot, and defaults prod-looking environments to `confirm = true`. It only ever proposes entries — the config file is the source of truth.

Then connect with any client:

```sh
psql "postgres://USER@127.0.0.2:15433/DB"   # staging
psql "postgres://USER@127.0.0.3:15434/DB"   # prod
```

## Connection profiles

So you don't have to look up the user/database every time, attach **connection profiles** to an environment and get a ready-to-paste URL on demand:

```sh
gcp-tui profile add staging      # prompts for user, database, password
gcp-tui profile list             # show profiles (never the password)
gcp-tui conn staging             # print the connection string
gcp-tui conn staging app --copy  # copy a named profile to the clipboard
```

The **password is stored in your OS keyring** (Secret Service / Keychain / Credential Manager), never in the config file — only the user, database, and sslmode are declared in TOML. For IAM-auth environments no password is stored; the proxy injects the token.

The generated URL uses `sslmode=disable` because the local hop to the proxy is plaintext loopback (the proxy itself provides TLS to Cloud SQL); `sslmode=require` would fail against the proxy.

## Secret Manager

For environments backed by a GCP project you can manage Secret Manager values without leaving the tool:

```sh
gcp-tui secrets pull staging          # export selected secrets to a .env file
gcp-tui secrets set prod DB_PASSWORD  # write a new secret version (creates if missing)
gcp-tui secrets diff staging prod     # compare which secret names exist in each env
```

`secrets pull` offers a multi-select of the project's secrets and warns if the target `.env` isn't gitignored. `secrets set` prompts for the value with a masked input and pipes it to gcloud over stdin, so the secret never appears in your shell history or the process list; it is a gated write, honouring the same typed-confirmation rule as `up` for `confirm = true` environments.

## Safety model

- **Distinct loopback IP + port per environment.** The strongest layer — the address itself tells you the environment. On macOS, non-`127.0.0.1` loopback IPs need `sudo ifconfig lo0 alias 127.0.0.2 up` (Linux routes all of `127.0.0.0/8` by default).
- **Typed confirmation** for any environment with `confirm = true`, before a tunnel starts or a write runs.
- **Non-interactive write gate** — reads are unrestricted; non-prod writes need `--yes` off a TTY; prod writes are impossible without an interactive terminal, so automation can't reach production state.
- **Service-account impersonation** — the one layer GCP enforces rather than gcp-tui. Calls run as a low-privilege service account, so a viewer-only identity can't mutate anything even if every check above were bypassed. Always shown, never chosen by the agent.
- **Pre-flight slot check** — refuses to start if the reserved address:port already has a listener (stale proxy or a squatter).
- **Single source of truth** — declared config, never filesystem guessing.

## License

[MIT](LICENSE)
