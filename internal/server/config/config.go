// Package config reads the configuration file of the master, server.yaml.
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/configfile"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/registry"
	"github.com/alekzonder/onedeploy/internal/secrets"
)

// Defaults of the keys that may be left out.
const (
	DefaultListen       = "127.0.0.1:8443"
	DefaultAgentTimeout = 90 * time.Second
	DefaultStepTimeout  = 15 * time.Minute
	DefaultCheckTimeout = 2 * time.Minute
	// DefaultSecretsInterval is how often the versions of the secrets are
	// looked at, when secrets.interval is not given.
	DefaultSecretsInterval = 60 * time.Second
	// DefaultRegistryInterval is how often the master reads the set of a
	// product from the registry, when registry.interval is not given.
	DefaultRegistryInterval = 30 * time.Second
	// MinRegistryInterval is the shortest registry.interval.
	MinRegistryInterval = 5 * time.Second
	// DefaultRegistryWait is registry.wait when it is not given.
	DefaultRegistryWait = 10 * time.Minute
	// MinRegistryWait is the shortest registry.wait: well above the
	// watcher's 2 s floor between looks plus one look, so that the look a
	// clean report asks for comes while the report is in force.
	MinRegistryWait = 5 * time.Second
	// DefaultLogMaxAge is how long the logs of deployments are kept, when
	// log.max_age is not given.
	DefaultLogMaxAge = 90 * 24 * time.Hour
	// MinLogMaxAge is the shortest log.max_age but 0 (for ever).
	MinLogMaxAge = 24 * time.Hour
	// DefaultNotifyCommand is notify.command when it is not given.
	DefaultNotifyCommand = "onenotify"
)

// NotifyKinds are the kinds of notifications, the values of notify.on;
// an absent on is all of them.
var NotifyKinds = []string{"release-failed", "plan-ready", "plan-failed", "apply-succeeded", "apply-failed",
	"apply-recovering", "apply-superseded", "agent-offline", "agent-online"}

// Deploy modes of an environment.
const (
	DeployAuto    = "auto"
	DeployApprove = "approve"
)

// Release modes of a product: whether the master makes the releases of
// the sets it reads in the registry by itself (auto) or a person makes
// them (approve).
const (
	ReleaseAuto    = "auto"
	ReleaseApprove = "approve"
)

// Config is the content of server.yaml.
type Config struct {
	Listen       string
	TLS          TLS
	Paths        Paths
	Log          Log
	AgentTimeout time.Duration
	StepTimeout  time.Duration
	CheckTimeout time.Duration
	Notify       Notify
	Secrets      Secrets
	Products     map[string]Product
}

// Secrets is the secrets provider of the master, which it asks for the
// versions of secrets only (metadata), never for a value.
type Secrets struct {
	// Provider is openbao; empty when the file has no secrets section:
	// then a service with secrets cannot be planned.
	Provider string
	// Interval is how often the versions of the secrets are looked at.
	Interval time.Duration
	// Params are the provider's params without path, its relative paths
	// resolved against the directory of the file.
	Params map[string]any
	// Path is the template of a secret's path (params.path), by default
	// secrets.DefaultPath.
	Path string
}

// Paths are the directories of the master.
type Paths struct {
	Data string
}

// Log says where and how the master logs, and how long it keeps the logs
// of deployments.
type Log struct {
	Level  string // debug, info, warn or error
	Dir    string // empty: stderr only
	Format string // text or json
	// MaxAge is how long the logs of deployments (and the tasks of the
	// agents) are kept after they ended; 0 keeps them for ever.
	MaxAge time.Duration
}

// Notify is how the master tells people what happens: through
// "<command> send" of onenotify.
type Notify struct {
	// Enabled is false without the section: nothing is sent.
	Enabled bool
	// Command is onenotify: a name looked up in PATH, or a path.
	Command string
	// Config is onenotify's configuration file (its --config); empty:
	// onenotify's default.
	Config string
	// Channels are the channels to send to; empty: every enabled one.
	Channels []string
	// Tags go with every message.
	Tags []string
	// On are the kinds that are sent (NotifyKinds).
	On []string
}

// TLS is the transport security of the listener: off, or a certificate and a key.
type TLS struct {
	Off       bool
	Cert, Key string
}

// UnmarshalYAML reads `off` or a mapping with cert and key.
func (t *TLS) UnmarshalYAML(n *yaml.Node) error {
	const hint = "tls must be given as off or with cert and key"
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value != "off" {
			return fmt.Errorf("line %d: tls %q: %s", n.Line, n.Value, hint)
		}
		*t = TLS{Off: true}
		return nil
	case yaml.MappingNode:
		var raw struct{ Cert, Key string }
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			switch k.Value {
			case "cert":
				raw.Cert = v.Value
			case "key":
				raw.Key = v.Value
			default:
				return fmt.Errorf("line %d: unknown key %q", k.Line, k.Value)
			}
		}
		if raw.Cert == "" || raw.Key == "" {
			return fmt.Errorf("line %d: %s", n.Line, hint)
		}
		*t = TLS{Cert: raw.Cert, Key: raw.Key}
		return nil
	}
	return fmt.Errorf("line %d: %s", n.Line, hint)
}

// Product is one product the master deploys.
type Product struct {
	// Release is ReleaseAuto or ReleaseApprove (the default).
	Release string
	// Registry is where the master reads the set of the product; zero
	// without the section: releases come only by "onedeploy release push".
	Registry     Registry
	Environments map[string]Environment
}

// Registry is where the master reads the set of a product: the
// description image and, through its product file, the images the
// services follow.
type Registry struct {
	// Description is host[:port]/path of the description image, without
	// a scheme or a tag; "" without the section.
	Description string
	// Interval is how often the master reads the set.
	Interval time.Duration
	// Wait is how long the master waits for the report of a build of
	// versions no report named.
	Wait time.Duration
	// Username and PasswordFile are the credentials of the registry of
	// the description, both or neither; the password is read from the
	// file, never kept here.
	Username     string
	PasswordFile string
	// CAFile is a CA the registry's certificate is signed by.
	CAFile string
}

// Environment is one environment of a product.
type Environment struct {
	Retry               api.RetryPolicy
	RequireDeployConfig bool
	Deploy              string // auto or approve
	After               string // another environment of the same product
}

type rawConfig struct {
	Retry        rawRetry    `yaml:"retry"`
	Listen       string      `yaml:"listen"`
	TLS          *TLS        `yaml:"tls"`
	Paths        rawPaths    `yaml:"paths"`
	Log          rawLog      `yaml:"log"`
	AgentTimeout string      `yaml:"agent_timeout"`
	StepTimeout  string      `yaml:"step_timeout"`
	CheckTimeout string      `yaml:"check_timeout"`
	Notify       *rawNotify  `yaml:"notify"`
	Secrets      *rawSecrets `yaml:"secrets"`
	Products     map[string]struct {
		// Release is a scalar; a node, so that a mapping (the old
		// release section) gets an error of its own. Kind 0: absent.
		Release      yaml.Node    `yaml:"release"`
		Registry     *rawRegistry `yaml:"registry"`
		Environments map[string]struct {
			Retry               rawRetry `yaml:"retry"`
			Deploy              string   `yaml:"deploy"`
			After               string   `yaml:"after"`
			RequireDeployConfig bool     `yaml:"require_deploy_config"`
		} `yaml:"environments"`
	} `yaml:"products"`
}

type rawLog struct {
	Level  string `yaml:"level"`
	Dir    string `yaml:"dir"`
	Format string `yaml:"format"`
	MaxAge string `yaml:"max_age"`
}

type rawNotify struct {
	Enabled  bool      `yaml:"enabled"`
	Command  string    `yaml:"command"`
	Config   string    `yaml:"config"`
	Channels []string  `yaml:"channels"`
	Tags     []string  `yaml:"tags"`
	On       *[]string `yaml:"on"`
}

type rawSecrets struct {
	Provider string         `yaml:"provider"`
	Interval string         `yaml:"interval"`
	Params   map[string]any `yaml:"params"`
}

type rawRegistry struct {
	Description  string `yaml:"description"`
	Interval     string `yaml:"interval"`
	Wait         string `yaml:"wait"`
	Username     string `yaml:"username"`
	PasswordFile string `yaml:"password_file"`
	CAFile       string `yaml:"ca_file"`
}

type rawPaths struct {
	Data string `yaml:"data"`
}

// DefaultPath is /etc/onedeploy/server.yaml for root, else
// $HOME/.config/onedeploy/server.yaml.
func DefaultPath() string { return configfile.DefaultPath("server.yaml") }

func defaultData() string {
	if configfile.IsRoot() {
		return "/var/lib/onedeploy"
	}
	return filepath.Join(configfile.Home(), ".local", "state", "onedeploy")
}

// Load reads and validates the file. Unknown keys are errors; relative paths
// are resolved against the directory of the file.
func Load(path string) (*Config, error) {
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
		Listen: raw.Listen,
		Paths:  Paths{Data: raw.Paths.Data},
		Log:    Log{Level: raw.Log.Level, Dir: raw.Log.Dir, Format: raw.Log.Format},
	}
	if raw.TLS == nil {
		return nil, errors.New("tls must be given as off or with cert and key")
	}
	c.TLS = *raw.TLS
	if err := c.setDefaults(&raw); err != nil {
		return nil, err
	}
	c.resolvePaths(dir)
	if err := c.setNotify(raw.Notify, dir); err != nil {
		return nil, err
	}
	if err := c.setSecrets(raw.Secrets, dir); err != nil {
		return nil, err
	}
	if err := c.setProducts(&raw, dir); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) setDefaults(raw *rawConfig) error {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.Paths.Data == "" {
		c.Paths.Data = defaultData()
	}
	if err := configfile.LogDefaults(&c.Log.Level, &c.Log.Format); err != nil {
		return err
	}
	maxAge, err := readMaxAge(raw.Log.MaxAge)
	if err != nil {
		return err
	}
	c.Log.MaxAge = maxAge
	for _, d := range []struct {
		key  string
		text string
		def  time.Duration
		to   *time.Duration
	}{
		{"agent_timeout", raw.AgentTimeout, DefaultAgentTimeout, &c.AgentTimeout},
		{"step_timeout", raw.StepTimeout, DefaultStepTimeout, &c.StepTimeout},
		{"check_timeout", raw.CheckTimeout, DefaultCheckTimeout, &c.CheckTimeout},
	} {
		v, err := configfile.Duration(d.key, d.text, d.def)
		if err != nil {
			return err
		}
		*d.to = v
	}
	return nil
}

func (c *Config) resolvePaths(dir string) {
	abs := func(p string) string { return configfile.Abs(dir, p) }
	c.TLS.Cert = abs(c.TLS.Cert)
	c.TLS.Key = abs(c.TLS.Key)
	c.Paths.Data = abs(c.Paths.Data)
	c.Log.Dir = abs(c.Log.Dir)
}

// readMaxAge reads log.max_age: a number of days ("90d"), a Go duration
// of at least a day, or 0 for ever; empty is the default.
func readMaxAge(text string) (time.Duration, error) {
	const what = "must be a number of days such as 90d, a duration such as 36h, or 0"
	var v time.Duration
	switch {
	case text == "":
		return DefaultLogMaxAge, nil
	case text == "0":
		return 0, nil
	case strings.HasSuffix(text, "d"):
		n, err := strconv.Atoi(strings.TrimSuffix(text, "d"))
		if err != nil || n < 0 || n > 100000 {
			return 0, fmt.Errorf("log.max_age %q: %s", text, what)
		}
		v = time.Duration(n) * 24 * time.Hour
	default:
		d, err := time.ParseDuration(text)
		if err != nil {
			return 0, fmt.Errorf("log.max_age %q: %s", text, what)
		}
		v = d
	}
	if v < MinLogMaxAge {
		return 0, fmt.Errorf("log.max_age %q: must be at least 1d, or 0 to keep the logs for ever", text)
	}
	return v, nil
}

// FormatAge writes a max_age as log.max_age is written: whole days as
// "90d", anything else as a Go duration.
func FormatAge(d time.Duration) string {
	if d > 0 && d%(24*time.Hour) == 0 {
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	}
	return d.String()
}

// setNotify reads the notify section: without one, or with enabled false,
// nothing is sent.
func (c *Config) setNotify(raw *rawNotify, dir string) error {
	if raw == nil {
		return nil
	}
	n := Notify{Enabled: raw.Enabled, Command: raw.Command, Channels: raw.Channels, Tags: raw.Tags, On: NotifyKinds}
	if n.Command == "" {
		n.Command = DefaultNotifyCommand
	}
	if strings.Contains(n.Command, "/") {
		n.Command = configfile.Abs(dir, n.Command)
	}
	n.Config = configfile.Abs(dir, raw.Config)
	if raw.On != nil {
		n.On = *raw.On
	}
	for _, k := range n.On {
		if !slices.Contains(NotifyKinds, k) {
			return fmt.Errorf("notify.on: unknown kind %q; the kinds are %s", k, strings.Join(NotifyKinds, ", "))
		}
	}
	for _, l := range []struct {
		key, what string
		values    []string
	}{{"notify.channels", "a channel", n.Channels}, {"notify.tags", "a tag", n.Tags}} {
		for _, v := range l.values {
			if v == "" {
				return fmt.Errorf("%s: %s must not be empty", l.key, l.what)
			}
			if strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return fmt.Errorf("%s: %q must not contain control characters", l.key, v)
			}
		}
	}
	c.Notify = n
	return nil
}

// setSecrets reads the secrets section: without one, there is no provider.
func (c *Config) setSecrets(raw *rawSecrets, dir string) error {
	c.Secrets = Secrets{Interval: DefaultSecretsInterval, Path: secrets.DefaultPath}
	if raw == nil {
		return nil
	}
	if raw.Provider == "" {
		return errors.New("secrets.provider is required")
	}
	if err := secrets.CheckProvider(raw.Provider); err != nil {
		return fmt.Errorf("secrets.provider %q: %w", raw.Provider, err)
	}
	interval, err := configfile.Duration("secrets.interval", raw.Interval, DefaultSecretsInterval)
	if err != nil {
		return err
	}
	params := maps.Clone(raw.Params)
	if params == nil {
		params = map[string]any{}
	}
	path := secrets.DefaultPath
	if v, ok := params["path"]; ok {
		s, ok := v.(string)
		if !ok {
			return errors.New("secrets.params: path must be a string")
		}
		if err := secrets.CheckPath(s); err != nil {
			return fmt.Errorf("secrets.params: path %w", err)
		}
		path = s
		delete(params, "path")
	}
	if _, err := secrets.ParseOpenBaoParams(params); err != nil {
		return fmt.Errorf("secrets.params: %w", err)
	}
	configfile.SecretsParams(dir, params)
	c.Secrets = Secrets{Provider: raw.Provider, Interval: interval, Params: params, Path: path}
	return nil
}

// Warnings are what is wrong with the configuration without making it
// unusable: an enabled notify whose command is not there, a token file of the secrets provider or a password file of a
// registry that its group or anybody can read, a provider reached by
// plain http on another host. (A registry on another host is always
// reached by https.)
func (c *Config) Warnings() []string {
	var out []string
	if c.Notify.Enabled {
		if _, err := exec.LookPath(c.Notify.Command); err != nil {
			where := "not found in PATH"
			if strings.Contains(c.Notify.Command, "/") {
				where = "not found or not executable"
			}
			out = append(out, fmt.Sprintf("notify.command %q: %s; notifications will fail until it is installed", c.Notify.Command, where))
		}
	}
	for _, pn := range slices.Sorted(maps.Keys(c.Products)) {
		if w := configfile.SecretFileWarning(c.Products[pn].Registry.PasswordFile, "the password of the registry"); w != "" {
			out = append(out, fmt.Sprintf("product %s: registry.password_file %s", pn, w))
		}
	}
	if c.Secrets.Provider == "" {
		return out
	}
	tf, _ := c.Secrets.Params["token_file"].(string)
	if w := configfile.TokenFileWarning(tf); w != "" {
		out = append(out, w)
	}
	addr, _ := c.Secrets.Params["addr"].(string)
	if host, ok := configfile.PlainHTTPHost(addr); ok {
		out = append(out, fmt.Sprintf("secrets.params.addr %s: the token of the secrets provider is sent without TLS to %s; use https://", addr, host))
	}
	return out
}

func (c *Config) setProducts(raw *rawConfig, dir string) error {
	retry, err := raw.Retry.policy(defaultRetry())
	if err != nil {
		return err
	}
	c.Products = map[string]Product{}
	for _, pn := range slices.Sorted(maps.Keys(raw.Products)) {
		rp := raw.Products[pn]
		if err := names.Check("product", pn); err != nil {
			return err
		}
		if len(rp.Environments) == 0 {
			return fmt.Errorf("product %q: at least one environment is required", pn)
		}
		reg, err := readRegistry(rp.Registry, dir)
		if err != nil {
			return fmt.Errorf("product %q: %w", pn, err)
		}
		mode, err := readReleaseMode(rp.Release, reg.Description != "")
		if err != nil {
			return fmt.Errorf("product %q: %w", pn, err)
		}
		p := Product{Release: mode, Registry: reg, Environments: map[string]Environment{}}
		for _, en := range slices.Sorted(maps.Keys(rp.Environments)) {
			re := rp.Environments[en]
			if err := names.Check("environment", en); err != nil {
				return fmt.Errorf("product %q: %w", pn, err)
			}
			if re.RequireDeployConfig && reg.Description == "" {
				return fmt.Errorf("product %q, environment %q: require_deploy_config needs registry.description", pn, en)
			}
			policy, err := re.Retry.policy(retry)
			if err != nil {
				return fmt.Errorf("product %q, environment %q: %w", pn, en, err)
			}
			e := Environment{Retry: policy, Deploy: re.Deploy, After: re.After, RequireDeployConfig: re.RequireDeployConfig}
			switch e.Deploy {
			case "":
				e.Deploy = DeployApprove
			case DeployAuto, DeployApprove:
			default:
				return fmt.Errorf("product %q, environment %q: deploy %q: must be auto or approve", pn, en, e.Deploy)
			}
			p.Environments[en] = e
		}
		if err := checkAfter(p); err != nil {
			return fmt.Errorf("product %q: %w", pn, err)
		}
		c.Products[pn] = p
	}
	return nil
}

// readReleaseMode reads the release key of a product: auto or approve,
// approve when absent or null (release:, release: ~); auto needs the
// registry section.
func readReleaseMode(n yaml.Node, hasRegistry bool) (string, error) {
	if n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null") {
		return ReleaseApprove, nil
	}
	if n.Kind != yaml.ScalarNode {
		return "", errors.New("release must be auto or approve; the registry is described by the registry section")
	}
	switch n.Value {
	case "", ReleaseApprove:
		return ReleaseApprove, nil
	case ReleaseAuto:
		if !hasRegistry {
			return "", errors.New(`release: auto needs the registry section: without it releases come only by "onedeploy release push"`)
		}
		return ReleaseAuto, nil
	}
	return "", fmt.Errorf("release %q: must be auto or approve", n.Value)
}

// readRegistry reads the registry section of a product; no section is the
// zero Registry.
func readRegistry(raw *rawRegistry, dir string) (Registry, error) {
	if raw == nil {
		return Registry{}, nil
	}
	if raw.Description == "" {
		return Registry{}, errors.New("registry.description is required")
	}
	if err := registry.CheckRef(raw.Description); err != nil {
		return Registry{}, fmt.Errorf("registry.description %w", err)
	}
	interval, err := durationAtLeast("registry.interval", raw.Interval, DefaultRegistryInterval, MinRegistryInterval)
	if err != nil {
		return Registry{}, err
	}
	wait, err := durationAtLeast("registry.wait", raw.Wait, DefaultRegistryWait, MinRegistryWait)
	if err != nil {
		return Registry{}, err
	}
	if (raw.Username == "") != (raw.PasswordFile == "") {
		return Registry{}, errors.New("registry.username and registry.password_file go together: give both or neither")
	}
	if raw.CAFile != "" && registry.IsPlainHTTP(raw.Description) {
		return Registry{}, fmt.Errorf("registry.ca_file is only for https; %s is on a loopback host, reached by http", raw.Description)
	}
	return Registry{Description: raw.Description, Interval: interval, Wait: wait, Username: raw.Username,
		PasswordFile: configfile.Abs(dir, raw.PasswordFile), CAFile: configfile.Abs(dir, raw.CAFile)}, nil
}

// durationAtLeast reads a duration that is at least least; empty is def.
func durationAtLeast(key, text string, def, least time.Duration) (time.Duration, error) {
	if text == "" {
		return def, nil
	}
	v, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("%s %q: must be a duration such as 30s or 15m", key, text)
	}
	if v < least {
		return 0, fmt.Errorf("%s %q: must be at least %s", key, text, least)
	}
	return v, nil
}

func checkAfter(p Product) error {
	for _, en := range slices.Sorted(maps.Keys(p.Environments)) {
		after := p.Environments[en].After
		if after == "" {
			continue
		}
		if after == en {
			return fmt.Errorf("environment %q: after must not name the environment itself", en)
		}
		if _, ok := p.Environments[after]; !ok {
			return fmt.Errorf("environment %q: after %q: there is no such environment in the product", en, after)
		}
	}
	for _, en := range slices.Sorted(maps.Keys(p.Environments)) {
		seen := map[string]bool{en: true}
		for cur := p.Environments[en].After; cur != ""; cur = p.Environments[cur].After {
			if seen[cur] {
				return fmt.Errorf("environment %q: after forms a cycle", en)
			}
			seen[cur] = true
		}
	}
	return nil
}

// HasEnvironment reports whether the product has the environment.
func (c *Config) HasEnvironment(product, environment string) bool {
	_, ok := c.Products[product].Environments[environment]
	return ok
}
