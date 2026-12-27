# AGENTS.md

Instructions for an AI assistant helping someone set up and run **gcp-tui**.

There are two jobs here. Find which one you're doing before you start:

- **[Job A: set it up](#job-a-set-it-up)** — the user is on their own machine and wants gcp-tui
  installed, authenticated, and configured. You are driving their shell.
- **[Job B: use it as a tool](#job-b-use-it-through-mcp)** — gcp-tui is already configured and
  exposed to you as an MCP server, and you want to read logs or inspect a database.

---

## What this tool is, in one paragraph

gcp-tui launches the Cloud SQL Auth Proxy for several GCP environments and exposes read
operations over them. Its reason for existing is safety: each environment binds a distinct
loopback slot (`127.0.0.2:15433`, `127.0.0.3:15434`, …) so a connection string encodes which
environment it points at, its own write commands need a human typing the environment name at a
real terminal in production, and — the part that matters most to you — every `gcloud` call can run as an
impersonated low-privilege service account instead of the user's own admin credentials.

Everything it runs is echoed before it runs. `--dry-run` prints the exact `gcloud` command and
executes nothing. Use it liberally.

---

## Job A: set it up

Work through these in order. Stop and report if a step fails rather than working around it.

### 1. Prerequisites

```sh
gcloud version          # required
cloud-sql-proxy --help  # required
psql --version          # optional, only if they'll use psql
```

If `gcloud` is missing, point them at https://cloud.google.com/sdk/docs/install. If
`cloud-sql-proxy` is missing, https://cloud.google.com/sql/docs/postgres/sql-proxy#install.
Do not try to install either silently.

Then install gcp-tui:

```sh
go install github.com/gpnaslund/gcp-tui@latest
```

### 2. Authentication — there are two credentials, not one

This trips people up constantly. gcloud commands use the **user credential**; the proxy uses
**Application Default Credentials**. They are separate, and both expire independently.

```sh
gcp-tui doctor
```

`doctor` checks both, tells the user which is missing or stale, and offers to run the right
`gcloud auth` flow. **It needs an interactive terminal** — it prompts. If you're running
non-interactively, tell the user to run it themselves rather than guessing at
`gcloud auth login` / `gcloud auth application-default login` on their behalf.

### 3. Declare environments

```sh
gcp-tui init
```

Interactive: lists their GCP projects, then the Cloud SQL instances in the chosen one, and lets
them pick. It auto-assigns the next free loopback slot and defaults anything that looks like
production to `confirm = true`. It only ever proposes — the config file stays the source of truth.

Config lives at `~/.config/gcp-tui/config.toml` (or `$XDG_CONFIG_HOME/gcp-tui/config.toml`).

Verify:

```sh
gcp-tui list
```

**Check that `confirm = true` is set on every production environment.** This is the flag that
makes prod unwritable from automation. If `init` guessed wrong — it matches on the string
"prod" in the project or instance name — say so and get it corrected.

### 4. Set up a read-only identity — do not skip this

This is the step that makes it safe to point an agent at the tool. Without it, every call runs
as the user's own account, which is usually a full admin.

```sh
gcp-tui identity setup
```

Interactive, and deliberately so — it creates IAM policy. It will:

1. Ask which project.
2. Ask for a service account id (default `gcp-tui-readonly`) and a short identity name
   (default `readonly`).
3. Ask what the identity is **for**, because different jobs need different reads and one
   account cannot honestly be two of them:
   - *Cloud SQL reads* — `roles/cloudsql.viewer` + `roles/logging.viewer` +
     `roles/secretmanager.viewer`. This is what gcp-tui itself does. **Recommend this one.**
   - *Terraform plan* — `roles/compute.viewer` + `roles/storage.objectViewer` +
     `roles/browser`. `plan` works, `apply` fails.
   - *`roles/viewer`* — reads every resource in the project, including data from services
     that have nothing to do with this tool. Convenient, not tight.
4. Print every `gcloud` command it is about to run, then require the **project ID typed back**
   before running any of them.
5. Create the service account, grant it the roles, and grant the user's own account
   `roles/iam.serviceAccountTokenCreator` on it — that last binding is what makes impersonation
   possible at all, and is separate from what the service account can then do.
6. Verify it works, and write the `[[identity]]` block into the config.
7. Offer, as two separate confirmations:
   - an **IAM deny policy** on the project denying `setIamPolicy` on the service account and
     the project plus `cloudsql.instances.update`/`delete`. Roles can be widened by a later
     grant; a deny cannot be out-voted, not even by `roles/owner`. **Recommend accepting it.**
     It needs `roles/iam.denyAdmin` on the project.
   - a **separate gcloud home for agents** at `~/.config/gcloud-agent`, whose gcloud config
     *and* Application Default Credentials both impersonate the read-only account. Setup
     prints the `"env": {"CLOUDSDK_CONFIG": "…"}` block to paste into Claude Code settings.
     With it set, everything an agent runs — `gcloud`, Terraform, client libraries, not only
     gcp-tui — acts as the read-only account.

   Declining either leaves the matching finding in `gcp-tui doctor --deep`.

   Be honest about the limit if you are the one explaining it: that directory still holds the
   user's own credential as the impersonation source, and a process that unsets
   `CLOUDSDK_CONFIG` is back to their full access. The env var scopes credentials, it does not
   contain a process. The deny policy is what holds when it is unset.

**The user has to run this themselves if you don't have an interactive terminal.** It refuses
non-interactively by design. Don't try to reproduce it by issuing the `gcloud` commands
yourself — the point of the guided flow is that the user sees and confirms them.

The permissions the user needs to run it: `roles/iam.serviceAccountAdmin` (or equivalent) and
the ability to set IAM policy on the project. If they get `PERMISSION_DENIED` here, that's the
cause — they need a project admin to run it or to grant them those roles.

Note: **a fresh IAM binding can take up to a minute to propagate.** If step 5 reports
`✗ cannot impersonate … yet`, that is usually not a real failure. Wait and re-check:

```sh
gcp-tui identity list --check
```

### 5. Confirm the identity actually applies

```sh
gcp-tui identity list --check      # what exists, and whether each one works
gcp-tui identity show staging      # which identity this env uses, and why
gcp-tui identity show prod
```

Then prove it reaches the command line, without running anything:

```sh
gcp-tui --dry-run sql databases staging
```

The printed command must end in `--impersonate-service-account=…`. If it doesn't, the identity
isn't being applied — check `default_identity` and the per-env `identity` binding in the config.

Which identity wins, first match:

1. `--identity <name>` on the command line (or `a` in the cockpit)
2. the environment's own `identity = "..."` binding
3. the config-wide `default_identity`
4. none — the user's own credentials

A name that isn't declared is a hard error, never a silent fallback. That's deliberate: a
typo'd `--identity` must not quietly hand back admin access.

### 6. Connection profiles (optional)

So the user doesn't have to look up user/database each time:

```sh
gcp-tui profile add staging     # prompts for user, database, password
gcp-tui conn staging            # prints a ready-to-paste URL
```

The **password goes to the OS keyring**, never the config file. For a protected environment `conn`
leaves it out when there is no interactive terminal, so you will not get it. The generated URL uses
`sslmode=disable` on purpose — the hop to the local proxy is plaintext loopback, and the proxy
provides TLS onward to Cloud SQL. `sslmode=require` will fail against the proxy. Don't
"fix" this.

### 7. Wire up the MCP server

```json
{
  "mcpServers": {
    "gcp-tui": { "command": "gcp-tui", "args": ["mcp"] }
  }
}
```

Then verify from the agent side: call `list_environments` and check that each environment
reports an `identity` / `service_account` and `read_only: true`. If `read_only` is false or the
identity is absent, the agent is running with the user's own access — say so plainly.

### Setup checklist

- [ ] `gcloud` and `cloud-sql-proxy` on PATH
- [ ] `gcp-tui doctor` clean — both user credential and ADC valid
- [ ] environments declared, `confirm = true` on every production one
- [ ] a read-only identity exists and `identity list --check` shows ✓
- [ ] `--dry-run` shows `--impersonate-service-account=` on the command line
- [ ] MCP server configured, and `list_environments` reports `read_only: true`

---

## Job B: use it through MCP

### Reads are free

`status`, `list_environments`, `sql_databases`, `sql_users`, `sql_describe`, `logs`,
`backups_list`, `secrets_list`, `connection_string`. Call `list_environments` first — it tells
you the environment names, which are protected, and which identity each runs as.

### Writes are gated twice, and you cannot open either gate

`backups_create` and `secrets_set` are the only writes. Two independent rules apply:

- **A protected (`confirm = true`) environment is refused outright.** The gate requires an
  interactive typed confirmation at a real terminal, and an MCP server has no terminal. There
  is no argument that changes this. Don't retry with different parameters.
- **A read-only identity refuses every write, on any environment.** `authorize: true` does not
  apply — it is you asserting intent, not permission — and GCP would deny the call regardless.

A non-prod write with a writable identity still needs `authorize: true` on the call.

If a write is genuinely needed, **say so and stop.** The correct outcome is telling the user
what needs running and letting them run it at their own terminal. Do not go looking for another
path to the same effect — another identity, or `gcloud` directly, routes around the protection the
user set up on purpose.

### You do not choose the identity

Over MCP, identity is resolved server-side from the user's config. No tool accepts it as an argument.
Report what you're running as; don't try to change it.

### Anything the tools don't cover

Use `gcp-tui gcloud <env> <args...>` in the shell, never plain `gcloud`: it runs as the
environment's role, and the user can see that from the command.

    gcp-tui gcloud prod run services list --format=json

`--dry-run` goes before `gcloud`; after it, it is gcloud's own argument. Don't run `auth` or `config`
this way: they act on the user's own login, which no role limits.

To read a database, use `gcp-tui run`. It opens the tunnel, puts the connection string in
`DATABASE_URL` and closes the tunnel afterwards:

    gcp-tui run <script>                                  # one the user named in the config
    gcp-tui run prod --profile iam-read -- ./report.py

The role decides what it may do, and nothing asks first. If it is denied, report that and stop.
Pass `--identity` only when the user told you which one to use.

### Secrets

`secrets_list` returns names only. `connection_string` never contains a stored
password. To read a database, use a profile with `iam_auth = true`.
Any value you pass to `secrets_set` travels through the conversation in plaintext, so it is the
wrong tool for a value that must stay hidden from you; tell the user to set it themselves.

---

## Failure modes worth recognising

| Symptom | Cause |
|---|---|
| `invalid_grant` / `invalid_rapt` from the proxy | ADC expired. `gcloud auth application-default login`. |
| "Reauthentication failed" from a gcloud call | The user credential expired — separate from ADC. `gcloud auth login`. |
| `✗ cannot impersonate` right after setup | IAM propagation. Wait ~60s, then `identity list --check`. |
| `PERMISSION_DENIED` on a read | The read-only identity is missing a role. `identity show <env> --check` lists what it actually holds. |
| `refusing to start: 127.0.0.x:154xx already has a listener` | A stale proxy or another process on the slot. `gcp-tui down <env>`. |
| Connection refused on `127.0.0.2` (macOS) | Non-`127.0.0.1` loopback aliases need `sudo ifconfig lo0 alias 127.0.0.2 up`. Linux routes all of `127.0.0.0/8` already. |
| `unknown identity "..."` | A typo, or the identity isn't declared in the config. This is intentional — it does not fall back. |

---

## Rules for you

- **`--dry-run` before anything that touches cloud state.** It prints the exact command and
  runs nothing.
- **Never work around a refusal.** The gates are the feature. A refused write means report and
  stop, not find another route.
- **Don't edit `config.toml` by hand when a command exists** (`init`, `identity setup`,
  `profile add`). They validate, allocate loopback slots without collisions, and put passwords
  in the keyring rather than on disk.
- **Never put a password in `config.toml`.** It belongs in the OS keyring, which
  `profile add` handles.
- **Say which identity is active** when you report on anything you did. If it's the user's own
  account, that is worth flagging, not glossing over.
