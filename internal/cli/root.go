// Package cli wires the cobra command tree.
package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/gpnaslund/gcp-tui/internal/identity"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

// Execute runs the root command.
func Execute() error {
	err := newRoot().Execute()
	if errors.Is(err, run.ErrDryRun) {
		return nil
	}
	return err
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "gcp-tui",
		Short: "Safe, transparent Cloud SQL Auth Proxy launcher for multiple GCP environments",
		Long: "gcp-tui discovers Cloud SQL instances via gcloud, stores them as declared\n" +
			"environments each bound to a distinct reserved loopback slot, and launches the\n" +
			"Cloud SQL Auth Proxy with auth checks, prod confirmation, and full command\n" +
			"transparency.",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(_ *cobra.Command, _ []string) {
			run.DryRun = flagDryRun
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			return runTUI()
		},
	}
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable JSON output")
	root.PersistentFlags().BoolVar(&flagDryRun, "dry-run", false, "print the gcloud commands that would run, run nothing")
	root.PersistentFlags().BoolVar(&flagYes, "yes", false, "assume yes for non-prod write confirmations")
	root.PersistentFlags().StringVar(&flagIdentity, "identity", identity.Unset,
		"service-account identity to impersonate (name from config); pass --identity= to use your own credentials")
	// The "unset" sentinel is an internal marker, not a value anyone can type;
	// showing it as the default in --help would be noise at best and misleading
	// at worst. Blanking DefValue suppresses the "(default ...)" annotation.
	root.PersistentFlags().Lookup("identity").DefValue = ""
	root.AddCommand(initCmd(), doctorCmd(), upCmd(), downCmd(), listCmd(), profileCmd(), connCmd(), secretsCmd(), statusCmd(), logsCmd(), sqlCmd(), backupsCmd(), mcpCmd(), identityCmd(), runCmd(), gcloudCmd())
	return root
}
