package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	labelPrefix   = "io.onedeploy."
	secretsTarget = "/run/secrets/"
)

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// The grammar of docker image references: an optional registry host with
// an optional port, then lower-case path components; a tag is a word of at
// most 128 characters.
var (
	imageNameRe = regexp.MustCompile(`^(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*(?::[0-9]+)?/)?` +
		`[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	digestRe   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imageTagRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// checkImage refuses a ref or version that docker would not read as an
// image name and tag.
func checkImage(a module.Artifact) error {
	if a.Digest != "" && !digestRe.MatchString(a.Digest) {
		return fmt.Errorf("artifact.digest must be a sha256 digest")
	}
	if !imageNameRe.MatchString(a.Ref) {
		return fmt.Errorf("artifact.ref %q is not a valid image name", a.Ref)
	}
	if !imageTagRe.MatchString(a.Version) {
		return fmt.Errorf("artifact.version %q is not a valid image tag", a.Version)
	}
	return nil
}

func imageName(a module.Artifact) string {
	if a.Digest != "" {
		return a.Ref + "@" + a.Digest
	}
	return a.Ref + ":" + a.Version
}

// rendered is the files of one service's compose project.
type rendered struct {
	Compose string // compose.yaml text
	Env     string // the text of the env file
	// EnvFile is the name of the env file in the service's directory,
	// app.<12 hex of the sha256 of Env>.env; the compose text names it.
	EnvFile string
	// ComposeFile is the name of the compose file in the service's
	// directory, compose.<12 hex of Hash>.yaml.
	ComposeFile string
	Hash        string // config hash, 16 hex characters
}

// envFileName is the content-addressed name of an env file.
func envFileName(env string) string {
	sum := sha256.Sum256([]byte(env))
	return "app." + hex.EncodeToString(sum[:])[:12] + ".env"
}

// project is the compose project name of the service, or of its slot.
func project(req module.Request) string {
	name := req.Product + "_" + req.Environment + "_" + req.Service
	if req.Slot != "" {
		name += "_" + req.Slot
	}
	return name
}

// secretFile is the file of the version of the secret the request names:
// the core writes it once and never rewrites it.
func secretFile(req module.Request, name string) string {
	return filepath.Join(req.SecretsDir, name, strconv.Itoa(req.Secrets[name]))
}

func render(req module.Request, p Params) (rendered, error) {
	if err := checkImage(req.Artifact); err != nil {
		return rendered{}, err
	}
	if err := p.validateExtra(); err != nil {
		return rendered{}, fmt.Errorf("invalid params: %w", err)
	}
	// The slot is checked by requestParams too; render is the last gate
	// before a file is written, whoever decoded the params.
	if err := p.validateSlot(req.Slot); err != nil {
		return rendered{}, fmt.Errorf("invalid params: %w", err)
	}
	env, err := renderEnv(p.Env, req.Secrets)
	if err != nil {
		return rendered{}, err
	}
	// The revision belongs to the image version and may be unknown at one
	// time and known at another; it must not recreate containers.
	envFile := envFileName(env)
	// Existing tag-based releases keep their hash. Image identity is checked separately.
	config := req
	config.Artifact.Digest = ""
	forHash, err := composeText(config, p, envFile, "", "")
	if err != nil {
		return rendered{}, err
	}
	sum := sha256.New()
	sum.Write([]byte(forHash))
	sum.Write([]byte{0})
	sum.Write([]byte(env))
	sum.Write([]byte{0})
	for _, name := range slices.Sorted(maps.Keys(req.Secrets)) {
		fmt.Fprintf(sum, "%s=%d\n", name, req.Secrets[name])
	}
	hash := hex.EncodeToString(sum.Sum(nil))[:16]
	compose, err := composeText(req, p, envFile, req.Artifact.Revision, hash)
	if err != nil {
		return rendered{}, err
	}
	return rendered{Compose: compose, Env: env, EnvFile: envFile, ComposeFile: composeFileName(hash), Hash: hash}, nil
}

func renderEnv(env map[string]json.RawMessage, secrets map[string]int) (string, error) {
	lines := map[string]string{}
	for k, v := range env {
		if !envKeyRe.MatchString(k) {
			return "", fmt.Errorf("env.%s: invalid variable name", k)
		}
		s, err := envValue(v)
		if err != nil {
			return "", fmt.Errorf("env.%s: %w", k, err)
		}
		lines[k] = s
	}
	for name := range secrets {
		key := strings.ToUpper(name) + "_FILE"
		if _, dup := lines[key]; dup {
			return "", fmt.Errorf("env.%s: conflicts with the variable of secret %s", key, name)
		}
		lines[key] = secretsTarget + name
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(lines)) {
		b.WriteString(k + "=" + lines[k] + "\n")
	}
	return b.String(), nil
}

// envValue returns the text of a JSON string, number or boolean exactly as
// the person wrote it; numbers are never parsed.
func envValue(raw json.RawMessage) (string, error) {
	text := strings.TrimSpace(string(raw))
	var s string
	switch {
	case strings.HasPrefix(text, `"`):
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("invalid string")
		}
	case text == "true" || text == "false":
		s = text
	case text != "" && (text[0] == '-' || (text[0] >= '0' && text[0] <= '9')):
		s = text
	default:
		return "", fmt.Errorf("must be a string, number or boolean")
	}
	if strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("value must not contain a newline")
	}
	return s, nil
}

func composeText(req module.Request, p Params, envFile, revision, hash string) (string, error) {
	labels := map[string]string{}
	for k, v := range p.Labels {
		labels[k] = v
	}
	labels[labelPrefix+"product"] = req.Product
	labels[labelPrefix+"environment"] = req.Environment
	labels[labelPrefix+"service"] = req.Service
	labels[labelPrefix+"version"] = req.Artifact.Version
	labels[labelPrefix+"revision"] = revision
	labels[labelPrefix+"config-hash"] = hash
	if req.Slot != "" {
		labels[labelPrefix+"slot"] = req.Slot
	}
	if p.Port != 0 {
		labels[labelPrefix+"port"] = strconv.Itoa(p.Port)
	}

	app := map[string]any{
		"image":             imageName(req.Artifact),
		"restart":           "unless-stopped",
		"env_file":          []any{map[string]any{"path": "./" + envFile, "format": "raw"}},
		"stop_grace_period": dur(p.StopGrace),
		"labels":            labels,
	}
	if h := p.Healthcheck; h != nil {
		hc := map[string]any{
			"test":     h.Test,
			"interval": dur(h.Interval),
			"timeout":  dur(h.Timeout),
			"retries":  h.Retries,
		}
		if h.StartPeriod > 0 {
			hc["start_period"] = dur(h.StartPeriod)
			hc["start_interval"] = "1s"
		}
		app["healthcheck"] = hc
	}
	if len(p.Volumes) > 0 {
		app["volumes"] = p.Volumes
	}
	if len(p.Ports) > 0 {
		app["ports"] = p.Ports
	}
	doc := map[string]any{}
	// Every version of a service answers to a name of its own.
	alias := req.Service
	if req.Slot != "" {
		alias += "-" + req.Slot
	}
	if len(p.Networks) > 0 {
		nets := map[string]any{}
		svcNets := map[string]any{}
		for _, n := range p.Networks {
			nets[n] = map[string]any{"external": true}
			svcNets[n] = map[string]any{"aliases": []any{alias}}
		}
		doc["networks"] = nets
		app["networks"] = svcNets
	}
	if len(req.Secrets) > 0 {
		names := slices.Sorted(maps.Keys(req.Secrets))
		top := map[string]any{}
		for _, n := range names {
			top[n] = map[string]any{"file": secretFile(req, n)}
		}
		doc["secrets"] = top
		app["secrets"] = names
	}
	for k, v := range p.Extra {
		app[k] = v
	}
	doc["services"] = map[string]any{"app": app}

	out, err := yaml.Marshal(escape(doc))
	if err != nil {
		return "", fmt.Errorf("render compose: %w", err)
	}
	return string(out), nil
}

// dur writes a duration as a Go duration string.
func dur(d duration) string { return time.Duration(d).String() }

// escape doubles every $ in every string value: compose interpolates them.
func escape(v any) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, "$", "$$")
	case json.Number:
		// Plain and without a tag, a number literal is written as it was
		// written to the module.
		return &yaml.Node{Kind: yaml.ScalarNode, Value: string(x)}
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = escape(s)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, s := range x {
			out[strings.ReplaceAll(k, "$", "$$")] = escape(s)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = escape(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[strings.ReplaceAll(k, "$", "$$")] = escape(e)
		}
		return out
	default:
		return v
	}
}
