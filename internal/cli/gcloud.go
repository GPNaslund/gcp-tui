package cli

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

func gcloudCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gcloud <env> <gcloud arguments...>",
		Short: "Run any gcloud command as the environment's role",
		Long: "Runs gcloud in the environment's project, as the environment's identity. What the\n" +
			"command may do is decided by that role in GCP, so there is no prompt here, also\n" +
			"not for a protected environment. gcp-tui's own flags go before \"gcloud\".",
		Example: "  gcp-tui gcloud prod run services list\n" +
			"  gcp-tui --identity prod-rw gcloud prod sql backups list --instance=app",
		Args: cobra.MinimumNArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return runGcloud(cfg, args[0], args[1:])
		},
	}
	// Stop at the environment: what follows are gcloud's own flags.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func runGcloud(cfg *config.Config, name string, args []string) error {
	env, ok := cfg.Find(name)
	if !ok {
		return fmt.Errorf("no environment %q in the config", name)
	}
	if err := applyIdentity(cfg, env); err != nil {
		return err
	}
	if activeIdentity.ServiceAccount() == "" {
		return fmt.Errorf("environment %q has no role to run as; bind one with identity = \"...\" in the config, or name one: gcp-tui --identity <name> gcloud %s ...", name, name)
	}
	// The project goes first, so one given in the command replaces it.
	err := run.Inherit("gcloud", append([]string{"--project=" + env.Project}, args...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return ExitCodeError{Code: exit.ExitCode()}
	}
	return err
}
