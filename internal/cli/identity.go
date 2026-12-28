package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/doctor"
	"github.com/gpnaslund/gcp-tui/internal/gcloud"
	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// A read-only identity is read-only *for a purpose*. The Cloud SQL set and the
// Terraform-plan set overlap barely at all, and one account cannot honestly be
// both: granting the union to be helpful is how an identity ends up with more
// than anyone intended, which is the drift the audit exists to catch.
type rolePurpose struct {
	key         string
	title       string
	description string
	roles       []string
}

var rolePurposes = []rolePurpose{
	{
		key:   "cloudsql",
		title: "Cloud SQL reads — what gcp-tui itself does",
		description: "Instances, databases, users, backups, logs and secret names. " +
			"Tighter than roles/viewer, which can read every resource in the project.",
		roles: []string{
			"roles/cloudsql.viewer",
			"roles/logging.viewer",
			"roles/secretmanager.viewer",
		},
	},
	{
		key:   "terraform-plan",
		title: "Terraform plan — read infrastructure, change nothing",
		description: "Compute and load-balancer reads plus the state bucket. " +
			"`terraform plan` works; `apply` fails, which is the point.",
		roles: []string{
			"roles/compute.viewer",
			"roles/storage.objectViewer",
			"roles/browser",
		},
	},
	{
		key:         "viewer",
		title:       "roles/viewer — read everything in the project",
		description: "Convenient, not tight: it reads every resource in the project, data included.",
		roles:       []string{"roles/viewer"},
	},
}

func findPurpose(key string) rolePurpose {
	for _, p := range rolePurposes {
		if p.key == key {
			return p
		}
	}
	return rolePurposes[0]
}

func identityCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "identity",
		Short: "Manage the service-account identities this tool impersonates",
		Long: "An identity is a service account gcp-tui impersonates when it calls gcloud,\n" +
			"so the credential doing the work is a low-privilege one rather than your own.\n" +
			"A read-only identity is what makes it safe to point an agent at this tool:\n" +
			"GCP itself refuses the write, not just gcp-tui's own gate.",
	}
	cmd.AddCommand(identityListCmd(), identityShowCmd(), identitySetupCmd())
	return cmd
}

type identityView struct {
	Name           string   `json:"name"`
	ServiceAccount string   `json:"service_account"`
	ReadOnly       bool     `json:"readonly"`
	Description    string   `json:"description"`
	Default        bool     `json:"default"`
	BoundEnvs      []string `json:"bound_envs"`
	Works          bool     `json:"impersonation_works"`
}

func identityListCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List configured identities",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if len(cfg.Identities) == 0 {
				return emit([]identityView{}, func() error {
					fmt.Fprintln(out, "No identities configured — every command runs as your own gcloud account.")
					fmt.Fprintln(out, "Run `gcp-tui identity setup` to create a read-only one.")
					return nil
				})
			}

			views := make([]identityView, len(cfg.Identities))
			for i, id := range cfg.Identities {
				v := identityView{
					Name:           id.Name,
					ServiceAccount: id.ServiceAccount,
					ReadOnly:       id.ReadOnly,
					Description:    id.Description,
					Default:        cfg.DefaultIdentity == id.Name,
				}
				for _, e := range cfg.Envs {
					if e.Identity == id.Name {
						v.BoundEnvs = append(v.BoundEnvs, e.Name)
					}
				}
				if check {
					v.Works, _, _ = gcloud.ImpersonationWorks(id.ServiceAccount)
				}
				views[i] = v
			}

			return emit(views, func() error {
				w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
				header := "NAME\tSERVICE ACCOUNT\tACCESS\tDEFAULT\tENVS"
				if check {
					header += "\tWORKS"
				}
				fmt.Fprintln(w, header)
				for _, v := range views {
					access := "write"
					if v.ReadOnly {
						access = "read-only"
					}
					def := ""
					if v.Default {
						def = "yes"
					}
					envs := strings.Join(v.BoundEnvs, ",")
					if envs == "" {
						envs = "—"
					}
					row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s", v.Name, v.ServiceAccount, access, def, envs)
					if check {
						mark := "✗"
						if v.Works {
							mark = "✓"
						}
						row += "\t" + mark
					}
					fmt.Fprintln(w, row)
				}
				return w.Flush()
			})
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "verify each identity can actually be impersonated (one gcloud call each)")
	return cmd
}

type identityShowView struct {
	Env            string   `json:"env"`
	Identity       string   `json:"identity"`
	ServiceAccount string   `json:"service_account"`
	ReadOnly       bool     `json:"readonly"`
	Source         string   `json:"source"`
	Reason         string   `json:"reason"`
	Works          bool     `json:"impersonation_works"`
	Roles          []string `json:"roles,omitempty"`
}

func identityShowCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "show [env]",
		Short: "Show which identity an environment runs as, and why",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			var env *config.Env
			envName := "(none)"
			if len(args) == 1 {
				e, ok := cfg.Find(args[0])
				if !ok {
					return fmt.Errorf("environment %q not found", args[0])
				}
				env, envName = e, e.Name
			}

			res, err := identity.Resolve(cfg, env, flagIdentity)
			if err != nil {
				return err
			}

			v := identityShowView{
				Env:            envName,
				ServiceAccount: res.ServiceAccount(),
				ReadOnly:       res.ReadOnly(),
				Source:         string(res.Source),
				Reason:         res.Explain(),
			}
			if res.Identity != nil {
				v.Identity = res.Identity.Name
				if check {
					v.Works, _, _ = gcloud.ImpersonationWorks(res.ServiceAccount())
					if env != nil {
						v.Roles, _ = gcloud.ServiceAccountRoles(env.Project, res.ServiceAccount())
					}
				}
			}

			return emit(v, func() error {
				fmt.Fprintf(out, "environment  %s\n", envName)
				fmt.Fprintf(out, "acting as    %s\n", res.Label())
				fmt.Fprintf(out, "because      %s\n", res.Explain())
				if check && res.Identity != nil {
					mark := "✗ cannot impersonate"
					if v.Works {
						mark = "✓ impersonation works"
					}
					fmt.Fprintf(out, "check        %s\n", mark)
					if len(v.Roles) > 0 {
						fmt.Fprintf(out, "roles        %s\n", strings.Join(v.Roles, ", "))
					}
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "verify the identity works and list the roles it actually holds")
	return cmd
}

func identitySetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Create a low-privilege service account and configure it as an identity",
		Long: "Walks through creating a service account, granting it read-only roles, and\n" +
			"granting your own account permission to impersonate it — showing every gcloud\n" +
			"command before it runs. Requires an interactive terminal.\n\n" +
			"It then offers the two controls that bind what gcp-tui never sees: an IAM deny\n" +
			"policy, which holds even if the account is granted more roles later, and a\n" +
			"separate gcloud home whose ADC impersonates too, so Terraform, client libraries\n" +
			"and an agent's own shell act as the read-only account as well.",
		RunE: func(_ *cobra.Command, _ []string) error { return runIdentitySetup() },
	}
}

// runIdentitySetup is the guided flow. It performs IAM policy writes, so it is
// gated the same way every other write in this tool is: it refuses without an
// interactive terminal, and requires the operator to type the project ID. There
// is no environment to confirm against here — the project is the blast radius,
// so the project ID is what gets typed.
func runIdentitySetup() error {
	if !stdinIsTTY() {
		return fmt.Errorf("`identity setup` creates service accounts and IAM bindings; it requires an interactive terminal")
	}
	if _, err := doctor.Ensure(true); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	// The setup itself must run as the operator, not as an identity: a
	// read-only service account cannot create service accounts, and silently
	// impersonating here would make the whole flow fail confusingly.
	run.Impersonate = ""

	account, ok, err := gcloud.ActiveAccount()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no active gcloud account; run `gcloud auth login` first")
	}

	project, err := pickProject()
	if err != nil {
		return err
	}
	if project == "" {
		return fmt.Errorf("no project selected")
	}

	saID := "gcp-tui-readonly"
	idName := "readonly"
	purposeKey := rolePurposes[0].key
	purposeOpts := make([]huh.Option[string], 0, len(rolePurposes))
	for _, p := range rolePurposes {
		purposeOpts = append(purposeOpts, huh.NewOption(p.title, p.key))
	}
	form := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("Service account id").Description("the part before the @").Value(&saID),
		huh.NewInput().Title("Identity name").Description("the short handle you'll pass to --identity").Value(&idName),
		huh.NewSelect[string]().
			Title("What is this identity for?").
			Description("Different jobs need different reads; one account cannot honestly be both.").
			Options(purposeOpts...).
			Value(&purposeKey),
	))
	if err := form.Run(); err != nil {
		return err
	}
	saID, idName = strings.TrimSpace(saID), strings.TrimSpace(idName)
	if saID == "" || idName == "" {
		return fmt.Errorf("service account id and identity name are both required")
	}
	if _, exists := cfg.FindIdentity(idName); exists {
		return fmt.Errorf("identity %q already exists in your config", idName)
	}

	purpose := findPurpose(purposeKey)
	roles := purpose.roles
	sa := gcloud.ServiceAccountEmail(project, saID)
	member := "serviceAccount:" + sa

	fmt.Fprintf(out, "\nThis will run, in project %s:\n\n", project)
	fmt.Fprintf(out, "  gcloud iam service-accounts create %s --project %s\n", saID, project)
	for _, r := range roles {
		fmt.Fprintf(out, "  gcloud projects add-iam-policy-binding %s --member %s --role %s\n", project, member, r)
	}
	fmt.Fprintf(out, "  gcloud iam service-accounts add-iam-policy-binding %s --member user:%s --role roles/iam.serviceAccountTokenCreator\n\n", sa, account)

	if !confirmFn(project) {
		return fmt.Errorf("aborted: confirmation did not match %q", project)
	}

	if _, err := gcloud.CreateServiceAccount(project, saID, "gcp-tui "+idName); err != nil {
		return fmt.Errorf("creating service account: %w", err)
	}
	for _, r := range roles {
		if err := gcloud.AddProjectIAMBinding(project, member, r); err != nil {
			return fmt.Errorf("granting %s: %w", r, err)
		}
	}
	if err := gcloud.AddServiceAccountIAMBinding(project, sa, "user:"+account, "roles/iam.serviceAccountTokenCreator"); err != nil {
		return fmt.Errorf("granting yourself permission to impersonate %s: %w", sa, err)
	}

	// A fresh binding is not always usable immediately, so report the probe
	// rather than asserting success we have not observed.
	works, why, err := gcloud.ImpersonationWorks(sa)
	switch {
	case err != nil:
		fmt.Fprintf(out, "\ncould not verify impersonation: %v\n", err)
	case works:
		fmt.Fprintf(out, "\n✓ impersonation works: %s\n", sa)
	default:
		fmt.Fprintf(out, "\n✗ cannot impersonate %s yet — IAM changes can take up to a minute to propagate.\n", sa)
		fmt.Fprintf(out, "  Recheck with: gcp-tui identity list --check\n  (%s)\n", why)
	}

	newID := config.Identity{
		Name:           idName,
		ServiceAccount: sa,
		ReadOnly:       true,
		Description:    strings.Join(roles, " + "),
	}
	cfg.Identities = append(cfg.Identities, newID)

	makeDefault := cfg.DefaultIdentity == ""
	var bind []string
	groups := []*huh.Group{huh.NewGroup(
		huh.NewConfirm().
			Title(fmt.Sprintf("Use %q for every environment by default?", idName)).
			Description("You can still override it per command with --identity.").
			Value(&makeDefault),
	)}
	if len(cfg.Envs) > 0 {
		opts := make([]huh.Option[string], 0, len(cfg.Envs))
		for _, e := range cfg.Envs {
			opts = append(opts, huh.NewOption(e.Name, e.Name))
		}
		groups = append(groups, huh.NewGroup(
			huh.NewMultiSelect[string]().
				Title("Bind it to specific environments").
				Description("Space to toggle, Enter to confirm. A binding overrides the default.").
				Options(opts...).
				Value(&bind),
		))
	}
	if err := huh.NewForm(groups...).Run(); err != nil {
		return err
	}
	if makeDefault {
		cfg.DefaultIdentity = idName
	}
	for _, name := range bind {
		if e, ok := cfg.Find(name); ok {
			e.Identity = idName
		}
	}

	if err := cfg.Save(); err != nil {
		return err
	}
	path, _ := config.Path()
	fmt.Fprintf(out, "\nAdded identity %q to %s\n", idName, path)
	fmt.Fprintf(out, "Verify with: gcp-tui identity show <env> --check\n")

	installPosture(project, sa, idName)
	return nil
}

// installPosture offers the two controls that bind things gcp-tui never sees.
// Both are optional and each is asked separately: declining leaves the matching
// `doctor` check failing, which is the honest outcome — a half-posture that
// reported clean would be worse than no posture at all.
//
// Nothing here is fatal. The service account exists by this point, so a failure
// is reported and the flow continues; re-running the individual command is
// always possible.
func installPosture(project, sa, idName string) {
	offerDenyPolicy(project, sa, idName)
	offerAgentHome(project, sa)
}

// offerDenyPolicy creates the deny policy from item 2 of the posture: the only
// control that still holds after someone adds a role next month.
func offerDenyPolicy(project, sa, idName string) {
	doc, err := gcloud.DenyPolicyFile(sa, gcloud.ReadOnlyDeniedPermissions)
	if err != nil {
		fmt.Fprintf(out, "\ncould not render a deny policy: %v\n", err)
		return
	}

	fmt.Fprintf(out, "\nA deny policy makes %s unable to escalate even if it is granted more roles later.\n", idName)
	fmt.Fprintf(out, "It denies, on project %s:\n\n", project)
	for _, perm := range gcloud.ReadOnlyDeniedPermissions {
		fmt.Fprintf(out, "  %s\n", perm)
	}
	fmt.Fprintf(out, "\nThe policy document:\n\n%s\n\n", indent(string(doc), "  "))
	fmt.Fprintf(out, "  gcloud iam policies create %s --attachment-point=%s --kind=denypolicies --policy-file=<the above>\n\n",
		gcloud.DenyPolicyID(sa), gcloud.DenyPolicyAttachmentPoint(project))

	create := true
	if err := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().
			Title("Create this deny policy?").
			Description("A deny beats every allow, including roles/owner. Declining leaves\nthe `deny-policy-absent` finding in `gcp-tui doctor --deep`.").
			Value(&create),
	)).Run(); err != nil || !create {
		return
	}

	if err := gcloud.CreateDenyPolicy(project, sa, gcloud.ReadOnlyDeniedPermissions); err != nil {
		fmt.Fprintf(out, "\ncreating the deny policy failed: %v\n", err)
		fmt.Fprintf(out, "  Deny policies need roles/iam.denyAdmin on the project.\n")
		return
	}
	fmt.Fprintf(out, "\n✓ deny policy %s created (it can take a minute to take effect)\n", gcloud.DenyPolicyID(sa))
}

// offerAgentHome builds the separate gcloud home from item 3: a config
// directory whose gcloud *and* ADC both impersonate, so a subprocess that never
// touches gcp-tui — Terraform, a client library, an agent's raw shell — still
// acts as the read-only account.
func offerAgentHome(project, sa string) {
	dir, err := gcloud.DefaultAgentConfigDir()
	if err != nil {
		return
	}

	fmt.Fprintf(out, "\nAn agent can be given its own gcloud home, so that everything it runs\nimpersonates %s — not just the commands that go through gcp-tui.\n", sa)

	create := true
	if err := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().
			Title("Set up a separate gcloud home for agents?").
			Description("Creates the directory, sets auth/impersonate_service_account in it, and runs\n`gcloud auth application-default login` there. The ADC login opens a browser.").
			Value(&create),
		huh.NewInput().Title("Directory").Value(&dir),
	)).Run(); err != nil || !create {
		return
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}

	if err := gcloud.SetupAgentHome(dir, project, sa); err != nil {
		fmt.Fprintf(out, "\nsetting up %s failed: %v\n", dir, err)
		return
	}
	fmt.Fprintf(out, "\n✓ agent gcloud home ready at %s\n", dir)
	printAgentEnv(dir, sa)
}

// printAgentEnv prints the settings block and, with it, what the block does not
// do. The env var scopes credentials; it is not a boundary, and a tool that
// implied otherwise would be selling the wrong guarantee.
func printAgentEnv(dir, sa string) {
	fmt.Fprintf(out, "\nPaste this into your Claude Code settings (~/.claude/settings.json):\n\n")
	fmt.Fprintf(out, "  \"env\": {\n    \"%s\": \"%s\"\n  }\n\n", gcloud.CloudSDKConfigEnv, dir)
	fmt.Fprintf(out, "What this does: every gcloud, Terraform and client-library call in that\n")
	fmt.Fprintf(out, "environment acts as %s.\n\n", sa)
	fmt.Fprintf(out, "What it does not do: %s still holds your own credential as the\n", dir)
	fmt.Fprintf(out, "impersonation source, and a process that unsets %s is back to\n", gcloud.CloudSDKConfigEnv)
	fmt.Fprintf(out, "your full access. The env var scopes credentials; it does not contain a\n")
	fmt.Fprintf(out, "process. The deny policy is what still holds when it is unset, and full\n")
	fmt.Fprintf(out, "containment is a container with no gcloud home in it at all.\n")
}

// indent prefixes every line, for showing a document inside prose.
func indent(text, prefix string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}
