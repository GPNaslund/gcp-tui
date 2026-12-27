package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gpnaslund/gcp-tui/internal/config"
	"github.com/gpnaslund/gcp-tui/internal/gate"
	"github.com/gpnaslund/gcp-tui/internal/gcloud"
	"github.com/gpnaslund/gcp-tui/internal/proxy"
	"github.com/gpnaslund/gcp-tui/internal/run"
	"github.com/gpnaslund/gcp-tui/internal/runner"
	"github.com/gpnaslund/gcp-tui/internal/secret"
)

// ExitCodeError carries the exit code of a command started by `run`, so
// gcp-tui can exit with the same one.
type ExitCodeError struct{ Code int }

func (e ExitCodeError) Error() string { return fmt.Sprintf("command exited with code %d", e.Code) }

// ensureAuth checks the one Google login the proxy uses. The gcloud login is a
// separate one that a run never touches. It does not offer to log in: that would
// write to stdout, which belongs to the command. Tests replace it.
var ensureAuth = func() error {
	const fix = "run: gcloud auth application-default login"
	if ok, err := gcloud.ADCExists(); err != nil {
		return err
	} else if !ok {
		return errors.New("no application default credentials, which the tunnel needs; " + fix)
	}
	if ok, err := gcloud.ADCValid(); err != nil {
		return err
	} else if !ok {
		return errors.New("application default credentials have expired; " + fix)
	}
	return nil
}

const defaultURLEnv = "DATABASE_URL"

func runCmd() *cobra.Command {
	var direct config.Script
	cmd := &cobra.Command{
		Use:   "run <script> [args...]  |  run <env> [flags] -- <command...>",
		Short: "Run a command with a database tunnel that closes when the command ends",
		Long: "Opens the tunnel, gives the command its connection string in an environment\n" +
			"variable, and closes the tunnel when the command ends. Nothing is exported to\n" +
			"your shell. Everything after a script's name is passed to the script as it is.",
		Example: "  gcp-tui run email-check --file ids.txt\n" +
			"  gcp-tui run staging --profile app --url-env DB_URL -- ./report.py",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			script, err := resolveRun(cmd, cfg, args, &direct)
			if err != nil {
				return err
			}
			return runScript(cfg, script)
		},
	}
	// Stop at the first name: what follows may be the script's own flags.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringVar(&direct.Profile, "profile", "", "connection profile (default: the environment's only one)")
	cmd.Flags().StringVar(&direct.URLEnv, "url-env", defaultURLEnv, "variable that receives the connection string")
	return cmd
}

// resolveRun turns the arguments into the script to run: a declared one with the
// rest as its arguments, or an environment plus the command after "--".
func resolveRun(cmd *cobra.Command, cfg *config.Config, args []string, direct *config.Script) (config.Script, error) {
	name, rest := args[0], args[1:]
	declared, isScript := cfg.FindScript(name)
	_, isEnv := cfg.Find(name)
	switch {
	case isScript && isEnv:
		return config.Script{}, fmt.Errorf("%q is both a script and an environment; rename one in the config", name)
	case isScript:
		if cmd.Flags().Changed("profile") || cmd.Flags().Changed("url-env") {
			return config.Script{}, fmt.Errorf("script %q takes its profile and url_env from the config", name)
		}
		s := *declared
		if len(s.Command) == 0 {
			return s, fmt.Errorf("script %q has no command in the config", name)
		}
		if s.URLEnv == "" {
			s.URLEnv = defaultURLEnv
		}
		s.Command = append(append([]string{}, s.Command...), rest...)
		return s, nil
	case isEnv:
		// A "--" before the environment would otherwise count as the one after it.
		early := cmd.Flags().ArgsLenAtDash() >= 0
		if err := cmd.Flags().Parse(rest); err != nil {
			return config.Script{}, err
		}
		run.DryRun = flagDryRun
		command := cmd.Flags().Args()
		if early || cmd.Flags().ArgsLenAtDash() != 0 || len(command) == 0 {
			return config.Script{}, fmt.Errorf("put the command after --, for example: gcp-tui run %s -- ./report.py", name)
		}
		s := *direct
		s.Name, s.Env, s.Command = name, name, command
		return s, nil
	default:
		return config.Script{}, fmt.Errorf("no script or environment %q in the config", name)
	}
}

func runScript(cfg *config.Config, s config.Script) error {
	declared, ok := cfg.Find(s.Env)
	if !ok {
		return fmt.Errorf("script %q uses unknown environment %q", s.Name, s.Env)
	}
	prof, err := resolveProfile(declared, s.Profile)
	if err != nil {
		return err
	}
	env := declared.ForProfile(*prof)
	if err := applyIdentity(cfg, declared); err != nil {
		return err
	}
	argv, err := expandHome(s.Command)
	if err != nil {
		return err
	}
	if run.DryRun {
		fmt.Fprintln(out, strings.Join(proxy.Command(env).Args, " "))
		fmt.Fprintln(out, printable(argv...))
		return run.ErrDryRun
	}

	if len(s.Secrets) > 0 {
		return fmt.Errorf("script %q needs secrets (%s), which gcp-tui cannot store yet", s.Name, strings.Join(s.Secrets, ", "))
	}
	for _, bin := range []string{"cloud-sql-proxy", argv[0]} {
		if _, err := exec.LookPath(bin); err != nil {
			return err
		}
	}
	if env.Confirm && !env.IAMAuth {
		return fmt.Errorf("profile %q on protected environment %q logs in with a password, and gcp-tui has no safe place to keep one yet; use a profile with iam_auth = true", prof.Name, env.Name)
	}
	fmt.Fprintf(bannerOut, "%s as database user %s: %s\n", printable(env.Name), printable(prof.User), printable(argv...))
	if err := authorizeRun(env); err != nil {
		return err
	}
	password, err := runPassword(env, *prof)
	if err != nil {
		return err
	}
	if err := ensureAuth(); err != nil {
		return err
	}

	bound, err := proxy.FreeSlot(env, cfg.Envs)
	if err != nil {
		return err
	}
	if bound.Port != env.Port {
		fmt.Fprintf(bannerOut, "port %d is in use, so this run uses %s:%d\n", env.Port, bound.Address, bound.Port)
	}
	code, err := runner.Run(bound, argv, runVars(s, bound.ConnString(*prof, password)))
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitCodeError{Code: code}
	}
	return nil
}

// authorizeRun applies the same terminal rule as every other protected action.
// Reading a protected database through a read-only identity with IAM login needs
// no typed name: that login cannot do more than the identity was given. An
// identity that names no account does not count, since the tunnel would then run
// as the operator.
func authorizeRun(env config.Env) error {
	switch gate.Decide(env.Confirm, stdinIsTTY(), flagYes, false) {
	case gate.Allow:
		return nil
	case gate.TypedConfirm:
		if env.IAMAuth && activeIdentity.ReadOnly() && activeIdentity.ServiceAccount() != "" {
			return nil
		}
		if !confirmFn(env.Name) {
			return fmt.Errorf("aborted: confirmation did not match %q", env.Name)
		}
		return nil
	default:
		if env.Confirm {
			return fmt.Errorf("refusing to run against protected environment %q without an interactive terminal; --yes does not apply", env.Name)
		}
		return fmt.Errorf("refusing to run against %q non-interactively; to authorize it, put --yes first: gcp-tui --yes run ...", env.Name)
	}
}

// runPassword returns the profile's password, or "" for IAM login. runScript has
// already refused a protected environment's password: any program running as the
// same user can read the keyring.
func runPassword(env config.Env, p config.Profile) (string, error) {
	if env.IAMAuth {
		return "", nil
	}
	pw, err := secret.Get(env.Name, p.Name)
	if err != nil {
		return "", fmt.Errorf("no stored password for %s/%s: %w", env.Name, p.Name, err)
	}
	return pw, nil
}

// printable joins words for the terminal, quoting any that could be misread or
// that hold control characters, which could redraw the line.
func printable(words ...string) string {
	shown := make([]string, len(words))
	for i, w := range words {
		if q := strconv.Quote(w); w == "" || q != `"`+w+`"` || strings.Contains(w, " ") {
			w = q
		}
		shown[i] = w
	}
	return strings.Join(shown, " ")
}

func runVars(s config.Script, url string) []string {
	vars := make([]string, 0, len(s.Vars)+1)
	for k, v := range s.Vars {
		vars = append(vars, k+"="+v)
	}
	sort.Strings(vars)
	return append(vars, s.URLEnv+"="+url)
}

// expandHome resolves a leading "~/", which no shell does for a config value.
func expandHome(argv []string) ([]string, error) {
	out := make([]string, len(argv))
	for i, a := range argv {
		if rest, ok := strings.CutPrefix(a, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			a = filepath.Join(home, rest)
		}
		out[i] = a
	}
	return out, nil
}
