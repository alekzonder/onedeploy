package agent

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/configfile"
	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/secrets"
)

// Defaults of the keys that may be left out.
const (
	DefaultStatusInterval = 30 * time.Second
	DefaultPollWait       = 30 * time.Second
)

// Config is the content of agent.yaml.
type Config struct {
	Name      string            // name: the name of the agent and of its token
	Master    string            // master: the URL of the master
	TokenFile string            // token_file: the file holding the agent's token
	CAFile    string            // ca_file: a CA the master's certificate is signed by
	Serves    []api.Pair        // serves
	Labels    map[string]string // labels
	Paths     Paths
	Secrets   Secrets // secrets: the provider the agent reads values from
	Log       Log
	// StatusInterval is how often the agent reports its services.
	StatusInterval time.Duration
	// PollWait is the longest wait of one poll for tasks; the master's
	// heartbeat caps it.
	PollWait time.Duration

	token string
}

// Secrets is the secrets provider of the agent, which it reads the values
// of the versions its tasks name from.
type Secrets struct {
	// Provider is openbao; empty when the file has no secrets section: then
	// a task that needs a secret the host does not have fails.
	Provider string
	// Params are the provider's params, its relative paths resolved
	// against the directory of the file.
	Params map[string]any
}

// Paths are the directories of the agent; both are absolute.
type Paths struct {
	Modules string // the modules directory
	State   string // the local state of the agent
}

// Log says where and how the agent logs.
type Log struct {
	Level  string // debug, info, warn or error
	Dir    string // empty: stderr only
	Format string // text or json
}

// Token is the agent's token, read from TokenFile. It is never logged or
// printed.
func (c *Config) Token() string { return c.token }

type rawConfig struct {
	Name           string            `yaml:"name"`
	Master         string            `yaml:"master"`
	TokenFile      string            `yaml:"token_file"`
	CAFile         string            `yaml:"ca_file"`
	Serves         []rawPair         `yaml:"serves"`
	Labels         map[string]string `yaml:"labels"`
	Paths          rawPaths          `yaml:"paths"`
	Secrets        *rawSecrets       `yaml:"secrets"`
	Log            rawLog            `yaml:"log"`
	StatusInterval string            `yaml:"status_interval"`
	PollWait       string            `yaml:"poll_wait"`
}

type rawSecrets struct {
	Provider string         `yaml:"provider"`
	Params   map[string]any `yaml:"params"`
}

type rawPair struct {
	Product     string `yaml:"product"`
	Environment string `yaml:"environment"`
}

type rawPaths struct {
	Modules string `yaml:"modules"`
	State   string `yaml:"state"`
}

type rawLog struct {
	Level  string `yaml:"level"`
	Dir    string `yaml:"dir"`
	Format string `yaml:"format"`
}

// DefaultConfigPath is /etc/onedeploy/agent.yaml for root, else
// $HOME/.config/onedeploy/agent.yaml.
func DefaultConfigPath() string { return configfile.DefaultPath("agent.yaml") }

func defaultState() string {
	if configfile.IsRoot() {
		return "/var/lib/onedeploy-agent"
	}
	return filepath.Join(configfile.Home(), ".local", "state", "onedeploy-agent")
}

// LoadConfig reads and validates agent.yaml and reads the token. Unknown
// keys are errors; relative paths are resolved against the directory of
// the file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := parse(data, filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parse(data []byte, dir string) (*Config, error) {
	var raw rawConfig
	if err := configfile.Decode(data, &raw); err != nil {
		return nil, err
	}
	c := &Config{
		Name: raw.Name, Master: raw.Master, Labels: raw.Labels,
		Log: Log{Level: raw.Log.Level, Format: raw.Log.Format, Dir: configfile.Abs(dir, raw.Log.Dir)},
	}
	if err := c.checkIdentity(); err != nil {
		return nil, err
	}
	if err := c.setServes(raw.Serves); err != nil {
		return nil, err
	}
	if err := c.setDefaults(&raw, dir); err != nil {
		return nil, err
	}
	if err := c.setSecrets(raw.Secrets, dir); err != nil {
		return nil, err
	}
	if raw.TokenFile == "" {
		return nil, errors.New("token_file is required")
	}
	c.TokenFile = configfile.Abs(dir, raw.TokenFile)
	tok, err := readToken(c.TokenFile)
	if err != nil {
		return nil, err
	}
	c.token = tok
	return c, nil
}

func (c *Config) checkIdentity() error {
	if c.Name == "" {
		return errors.New("name is required")
	}
	if err := names.Check("agent", c.Name); err != nil {
		return err
	}
	if c.Master == "" {
		return errors.New("master is required")
	}
	u, err := url.Parse(c.Master)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("master %q: must be an http or https URL such as https://deploy.example.org:8443", c.Master)
	}
	return nil
}

func (c *Config) setServes(raw []rawPair) error {
	if len(raw) == 0 {
		return errors.New("serves: at least one product and environment is required")
	}
	seen := map[api.Pair]bool{}
	for _, r := range raw {
		p := api.Pair{Product: r.Product, Environment: r.Environment}
		if err := names.Check("product", p.Product); err != nil {
			return fmt.Errorf("serves: %w", err)
		}
		if err := names.Check("environment", p.Environment); err != nil {
			return fmt.Errorf("serves: %w", err)
		}
		if seen[p] {
			return fmt.Errorf("serves: %s/%s is repeated", p.Product, p.Environment)
		}
		seen[p] = true
		c.Serves = append(c.Serves, p)
	}
	return nil
}

func (c *Config) setDefaults(raw *rawConfig, dir string) error {
	if err := configfile.LogDefaults(&c.Log.Level, &c.Log.Format); err != nil {
		return err
	}
	var err error
	if c.StatusInterval, err = configfile.Duration("status_interval", raw.StatusInterval, DefaultStatusInterval); err != nil {
		return err
	}
	if c.PollWait, err = configfile.Duration("poll_wait", raw.PollWait, DefaultPollWait); err != nil {
		return err
	}
	c.CAFile = configfile.Abs(dir, raw.CAFile)
	c.Paths.Modules = configfile.Abs(dir, raw.Paths.Modules)
	if c.Paths.Modules == "" {
		c.Paths.Modules = modules.DefaultDir()
	}
	c.Paths.State = configfile.Abs(dir, raw.Paths.State)
	if c.Paths.State == "" {
		c.Paths.State = defaultState()
	}
	// A default can still be relative ($ONEDEPLOY_MODULES, no home).
	for _, p := range []*string{&c.Paths.Modules, &c.Paths.State} {
		abs, err := filepath.Abs(*p)
		if err != nil {
			return err
		}
		*p = abs
	}
	return nil
}

// setSecrets reads the secrets section: without one, there is no provider.
func (c *Config) setSecrets(raw *rawSecrets, dir string) error {
	if raw == nil {
		return nil
	}
	if raw.Provider == "" {
		return errors.New("secrets.provider is required")
	}
	if err := secrets.CheckProvider(raw.Provider); err != nil {
		return fmt.Errorf("secrets.provider %q: %w", raw.Provider, err)
	}
	params := maps.Clone(raw.Params)
	if params == nil {
		params = map[string]any{}
	}
	if _, err := secrets.ParseOpenBaoParams(params); err != nil {
		return fmt.Errorf("secrets.params: %w", err)
	}
	configfile.SecretsParams(dir, params)
	c.Secrets = Secrets{Provider: raw.Provider, Params: params}
	return nil
}

// Warnings are what is wrong with the configuration without making it
// unusable: a token file (the agent's, the secrets provider's) that its
// group or anybody can read, a secrets provider reached by plain http on
// another host.
func (c *Config) Warnings() []string {
	var out []string
	files := []string{c.TokenFile}
	if c.Secrets.Provider != "" {
		tf, _ := c.Secrets.Params["token_file"].(string)
		files = append(files, tf)
	}
	for _, f := range files {
		if w := configfile.TokenFileWarning(f); w != "" {
			out = append(out, w)
		}
	}
	addr, _ := c.Secrets.Params["addr"].(string)
	if host, ok := configfile.PlainHTTPHost(addr); ok && c.Secrets.Provider != "" {
		out = append(out, fmt.Sprintf("secrets.params.addr %s: the token of the secrets provider and the secret values are sent without TLS to %s; use https://", addr, host))
	}
	return out
}

// readToken reads the token: a regular file holding one non-empty line.
// Errors never carry the content.
func readToken(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("token_file %s: not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	tok := strings.TrimSpace(string(data))
	switch {
	case tok == "":
		return "", fmt.Errorf("token_file %s is empty", path)
	case strings.ContainsAny(tok, "\r\n"):
		return "", fmt.Errorf("token_file %s must hold the token on one line", path)
	}
	return tok, nil
}
