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

// readonlyRoles is the tight alternative to roles/viewer: just enough to do
// everything this tool's read surfaces do, and nothing else. roles/viewer is
// broader — it can read every resource in the project, including other services'
// data — so it is offered as the convenient default rather than the safe one.
var readonlyRoles = []string{
	"roles/cloudsql.viewer",
	"roles/logging.viewer",
	"roles/secretmanager.viewer",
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
			"command before it runs. Requires an interactive terminal.",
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
	tightRoles := true
	form := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("Service account id").Description("the part before the @").Value(&saID),
		huh.NewInput().Title("Identity name").Description("the short handle you'll pass to --identity").Value(&idName),
		huh.NewConfirm().
			Title("Grant only the roles gcp-tui needs?").
			Description("Yes: cloudsql.viewer + logging.viewer + secretmanager.viewer.\nNo: roles/viewer, which can read everything in the project.").
			Value(&tightRoles),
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

	roles := readonlyRoles
	if !tightRoles {
		roles = []string{"roles/viewer"}
	}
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
	return nil
}
