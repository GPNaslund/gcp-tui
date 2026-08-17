package cli

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/doctor"
	"github.com/gpnaslund/gcp-tui/internal/run"
)

type doctorView struct {
	Readiness doctor.Result  `json:"readiness"`
	Findings  []doctor.Check `json:"findings"`
	Deep      bool           `json:"deep"`
}

func doctorCmd() *cobra.Command {
	var deep, fix bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check prerequisites and auth, and audit the safety setup for drift",
		Long: "Two kinds of finding. Readiness gaps stop the tool working and are offered as fixes\n" +
			"immediately. Posture findings are places the impersonation setup has drifted from safe —\n" +
			"everything still works, which is exactly why they go unnoticed. Posture findings never\n" +
			"block a command.",
		RunE: func(_ *cobra.Command, _ []string) error {
			r, err := doctor.Ensure(true)
			if err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			// The audit runs as the operator: it asks what identities are
			// granted, which an impersonated read-only identity generally
			// cannot see, and impersonating here would report absences that
			// are really just its own blind spots. NoImpersonation rather than
			// empty, because empty defers to gcloud's ambient impersonation —
			// which is precisely the setting this audit tells people to turn
			// on, and which would then silently scope every probe to one
			// project's service account.
			restore := run.Impersonate
			run.Impersonate = run.NoImpersonation
			findings := doctor.Audit(cfg, deep)
			run.Impersonate = restore

			if err := emit(doctorView{Readiness: r, Findings: findings, Deep: deep}, func() error {
				printDoctor(r)
				printFindings(findings, deep)
				return nil
			}); err != nil {
				return err
			}

			if fix && !flagJSON {
				return applyFixes(findings)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&deep, "deep", false, "also run the checks that call the GCP API (roles, impersonation, IAM bindings)")
	cmd.Flags().BoolVar(&fix, "fix", false, "offer to run the fix for each finding that has one")
	return cmd
}

func printDoctor(r doctor.Result) {
	fmt.Fprintln(out)
	fmt.Fprintln(out, check(r.GcloudInstalled), "gcloud CLI")
	fmt.Fprintln(out, check(r.ProxyInstalled), "cloud-sql-proxy")
	fmt.Fprintln(out, check(r.PsqlInstalled), "psql (optional)")
	switch {
	case !r.HasAccount:
		fmt.Fprintln(out, check(false), "no active gcloud account")
	case !r.AccountValid:
		fmt.Fprintln(out, check(false), "gcloud account:", r.ActiveAccount, "— expired; run: gcloud auth login")
	default:
		fmt.Fprintln(out, check(true), "gcloud account:", r.ActiveAccount)
	}
	switch {
	case !r.HasADC:
		fmt.Fprintln(out, check(false), "application default credentials (ADC)")
	case !r.ADCValid:
		fmt.Fprintln(out, check(false), "application default credentials (ADC) — expired; run: gcloud auth application-default login")
	default:
		fmt.Fprintln(out, check(true), "application default credentials (ADC)")
	}
}

func printFindings(findings []doctor.Check, deep bool) {
	fmt.Fprintln(out)
	if len(findings) == 0 {
		fmt.Fprintln(out, "safety posture: nothing to report")
		if !deep {
			fmt.Fprintln(out, "(local checks only — `doctor --deep` also asks GCP what these identities can actually do)")
		}
		return
	}

	fmt.Fprintf(out, "safety posture: %d finding(s)\n", len(findings))
	for _, f := range findings {
		marker := "!"
		if f.Severity == doctor.Info {
			marker = "·"
		}
		where := ""
		if f.Env != "" {
			where = " [" + f.Env + "]"
		}
		fmt.Fprintf(out, "\n  %s %s%s\n", marker, f.Finding, where)
		for _, line := range wrapDetail(f.Detail) {
			fmt.Fprintf(out, "    %s\n", line)
		}
		if len(f.Fix) > 0 {
			fmt.Fprintf(out, "    fix: %s\n", strings.Join(f.Fix, " "))
		}
		fmt.Fprintf(out, "    id:  %s\n", f.ID)
	}
	if !deep {
		fmt.Fprintln(out, "\n(local checks only — `doctor --deep` also asks GCP what these identities can actually do)")
	}
	fmt.Fprintln(out, "Suppress one with [doctor] ignore = [\"<id>\"] in your config.")
}

// wrapDetail breaks a detail line at word boundaries so findings stay readable
// in a narrow terminal without depending on the cockpit's reflow.
func wrapDetail(s string) []string {
	const width = 76
	if s == "" {
		return nil
	}
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		// Counted in runes, not bytes: these details contain em dashes, and
		// byte-counting wraps those lines short enough to look ragged.
		case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// applyFixes offers each automatable finding in turn. It deliberately touches
// only local state — gcloud config and credentials. Nothing here grants or
// revokes IAM; that stays in `identity setup`, behind its typed project ID.
func applyFixes(findings []doctor.Check) error {
	offered := 0
	for _, f := range findings {
		if len(f.Fix) == 0 {
			continue
		}
		offered++
		fmt.Fprintf(out, "\n%s\n", f.Finding)
		if !confirmRun(strings.Join(f.Fix, " ")) {
			continue
		}
		if err := run.Inherit(f.Fix[0], f.Fix[1:]...); err != nil {
			fmt.Fprintf(out, "  failed: %v\n", err)
		}
	}
	if offered == 0 {
		fmt.Fprintln(out, "\nNothing here has an automatic fix.")
	}
	return nil
}
