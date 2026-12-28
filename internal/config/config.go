package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Env is one declared Cloud SQL environment: a tunnel target plus the reserved
// loopback slot it always binds to. The (Address, Port) pair is the safety
// mechanism — it makes a connection string structurally encode which
// environment it targets, so prod can never be mistaken for localhost.
type Env struct {
	Name     string `toml:"name"`
	Project  string `toml:"project"`
	Instance string `toml:"instance"` // full connection name: project:region:instance
	Address  string `toml:"address"`  // reserved loopback IP, e.g. 127.0.0.2
	Port     int    `toml:"port"`     // reserved port, e.g. 15433
	IAMAuth  bool   `toml:"iam_auth"` // pass --auto-iam-authn to the proxy
	Confirm  bool   `toml:"confirm"`  // require typed confirmation before connecting
	Identity string `toml:"identity"` // name of the Identity to impersonate here

	Profiles []Profile `toml:"profile"`
}

// Identity is a service account this tool impersonates when it calls gcloud, so
// the credential doing the work is a low-privilege one rather than the
// operator's own (usually admin) account.
//
// This is the second wall in the safety model, and the only one GCP itself
// enforces: Confirm and the write gate are our own checks and only bind code
// paths we wrote, whereas an identity with viewer-only IAM cannot mutate
// anything no matter what calls it. ReadOnly is the declaration that a given
// service account is meant to be one of those — the gate refuses writes while
// it is active so the operator gets a clear refusal rather than an opaque 403.
type Identity struct {
	Name           string `toml:"name"`            // short handle used in config and on the CLI
	ServiceAccount string `toml:"service_account"` // full SA email to impersonate
	ReadOnly       bool   `toml:"readonly"`        // refuse writes locally while active
	Description    string `toml:"description"`
}

// Profile is a stored set of database connection details attached to an Env, so
// a ready-to-use connection string can be produced without looking values up.
// The password is never stored here — it lives in the OS keyring.
type Profile struct {
	Name    string `toml:"name"`
	User    string `toml:"user"`
	DBName  string `toml:"dbname"`
	SSLMode string `toml:"sslmode"` // "disable" for the proxy's plaintext loopback hop

	// IAMAuth logs this profile in with the active Google identity instead of a
	// password. It is per profile because one instance often needs both: IAM for
	// everyday reads, a password user for the rare write.
	IAMAuth bool `toml:"iam_auth,omitempty"`
}

// Script is a command declared once, with the database and variables it needs,
// so `gcp-tui run <name>` is all there is to type.
type Script struct {
	Name    string            `toml:"name"`
	Command []string          `toml:"command"`
	Env     string            `toml:"env"`     // name of the Env to tunnel to
	Profile string            `toml:"profile"` // optional when the env has exactly one
	URLEnv  string            `toml:"url_env"` // variable that receives the connection string
	Secrets []string          `toml:"secrets,omitempty"`
	Vars    map[string]string `toml:"vars,omitempty"` // plain values, never secrets
}

// Config is the full declared set of environments. It is the single source of
// truth; the discovery flow (init) only ever proposes entries into it.
type Config struct {
	// DefaultIdentity names the Identity used for any environment that does not
	// bind one of its own. Empty means "run as yourself" — the tool's behaviour
	// before impersonation existed, and still the default for an untouched config.
	DefaultIdentity string     `toml:"default_identity"`
	Identities      []Identity `toml:"identity"`
	Envs            []Env      `toml:"env"`
	Scripts         []Script   `toml:"script,omitempty"`
	Doctor          Doctor     `toml:"doctor"`
}

// Doctor holds the posture audit's own settings.
type Doctor struct {
	// Ignore lists check IDs to suppress. Several audit findings are judgement
	// calls rather than defects — whether an environment should default to a
	// write identity is the operator's call, not the tool's. A warning that
	// cannot be dismissed is a warning you learn to scroll past, which costs the
	// findings that do matter.
	Ignore []string `toml:"ignore"`
}

// Ignored reports whether a check ID has been suppressed.
func (d Doctor) Ignored(id string) bool {
	for _, i := range d.Ignore {
		if i == id {
			return true
		}
	}
	return false
}

// FindIdentity returns the identity with the given name.
func (c *Config) FindIdentity(name string) (*Identity, bool) {
	for i := range c.Identities {
		if c.Identities[i].Name == name {
			return &c.Identities[i], true
		}
	}
	return nil, false
}

const (
	slotBaseOctet = 2     // 127.0.0.2 — leaves 127.0.0.1 for local Postgres
	slotBasePort  = 15433 // distinct from 5432 so the port is a second signal
)

func dir() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "gcp-tui"), nil
}

// Path returns the absolute path of the config file.
func Path() (string, error) {
	d, err := dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.toml"), nil
}

// Load reads the config, returning an empty Config (not an error) when the file
// does not exist yet — a fresh install has nothing declared.
func Load() (*Config, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

// Save writes the config with owner-only permissions.
func (c *Config) Save() error {
	d, err := dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d, "config.toml"), data, 0o600)
}

// Find returns the environment with the given name.
func (c *Config) Find(name string) (*Env, bool) {
	for i := range c.Envs {
		if c.Envs[i].Name == name {
			return &c.Envs[i], true
		}
	}
	return nil, false
}

// FindScript returns the declared script with the given name.
func (c *Config) FindScript(name string) (*Script, bool) {
	for i := range c.Scripts {
		if c.Scripts[i].Name == name {
			return &c.Scripts[i], true
		}
	}
	return nil, false
}

// ForProfile returns the environment as this profile connects to it: IAM login
// is on when either of them asks for it.
func (e Env) ForProfile(p Profile) Env {
	e.IAMAuth = e.IAMAuth || p.IAMAuth
	return e
}

// NextSlot returns the next reserved (address, port) not already claimed by an
// existing environment. The first env gets 127.0.0.2:15433, the next
// 127.0.0.3:15434, and so on, in lockstep.
func (c *Config) NextSlot() (string, int) {
	used := map[string]bool{}
	for _, e := range c.Envs {
		used[fmt.Sprintf("%s:%d", e.Address, e.Port)] = true
	}
	for i := 0; i < 250; i++ {
		addr := fmt.Sprintf("127.0.0.%d", slotBaseOctet+i)
		port := slotBasePort + i
		if !used[fmt.Sprintf("%s:%d", addr, port)] {
			return addr, port
		}
	}
	return "", 0
}

// FindProfile returns the named profile on this environment.
func (e *Env) FindProfile(name string) (*Profile, bool) {
	for i := range e.Profiles {
		if e.Profiles[i].Name == name {
			return &e.Profiles[i], true
		}
	}
	return nil, false
}

// RemoveProfile drops the named profile, reporting whether it existed.
func (e *Env) RemoveProfile(name string) bool {
	for i := range e.Profiles {
		if e.Profiles[i].Name == name {
			e.Profiles = append(e.Profiles[:i], e.Profiles[i+1:]...)
			return true
		}
	}
	return false
}

// InstanceName returns the bare Cloud SQL instance name: the segment after the
// last ':' in the full connection name (project:region:instance). When the
// value has no ':', the whole string is the instance name.
func (e Env) InstanceName() string {
	if i := strings.LastIndex(e.Instance, ":"); i >= 0 {
		return e.Instance[i+1:]
	}
	return e.Instance
}

// DatabaseID is the Cloud Logging resource.labels.database_id for this env:
// "project:instance". It pairs Project with the bare instance name, matching the
// identifier Cloud Logging records against Cloud SQL log entries.
func (e Env) DatabaseID() string {
	return e.Project + ":" + e.InstanceName()
}

// ConnString builds a Postgres URL for a profile against this environment's
// reserved slot. Pass an empty password for IAM auth (the proxy injects the
// token). net/url handles escaping of special characters in user and password.
func (e Env) ConnString(p Profile, password string) string {
	sslmode := p.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	u := url.URL{
		Scheme: "postgresql",
		Host:   fmt.Sprintf("%s:%d", e.Address, e.Port),
		Path:   "/" + p.DBName,
	}
	switch {
	case password != "":
		u.User = url.UserPassword(p.User, password)
	case p.User != "":
		u.User = url.User(p.User)
	}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	u.RawQuery = q.Encode()
	return u.String()
}
