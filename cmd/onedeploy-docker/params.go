package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// duration is a time.Duration written in JSON as a Go duration string ("10s").
type duration time.Duration

// UnmarshalJSON reads a non-negative duration string.
func (d *duration) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil // unset: the default stays
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("must be a duration string such as \"10s\"")
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q", s)
	}
	if v < 0 {
		return fmt.Errorf("duration %q must not be negative", s)
	}
	*d = duration(v)
	return nil
}

// MarshalJSON writes the duration as a string.
func (d duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d duration) String() string { return time.Duration(d).String() }

// Healthcheck replaces the image's own HEALTHCHECK.
type Healthcheck struct {
	Test        []string `json:"test"`
	Interval    duration `json:"interval"`
	Timeout     duration `json:"timeout"`
	StartPeriod duration `json:"start_period"`
	Retries     int      `json:"retries"`
}

// Params are the params of the docker module.
type Params struct {
	Port        int                        `json:"port"`
	Replicas    int                        `json:"replicas"`
	Env         map[string]json.RawMessage `json:"env"`
	Volumes     []string                   `json:"volumes"`
	Networks    []string                   `json:"networks"`
	Labels      map[string]string          `json:"labels"`
	Healthcheck *Healthcheck               `json:"healthcheck"`
	Drain       struct {
		Command string   `json:"command"`
		Wait    duration `json:"wait"`
	} `json:"drain"`
	StopGrace duration `json:"stop_grace"`
	Rollout   struct {
		Strategy string   `json:"strategy"`
		Timeout  duration `json:"timeout"`
		Settle   duration `json:"settle"`
	} `json:"rollout"`
	KeepImages int      `json:"keep_images"`
	Extra      extraMap `json:"extra"`
}

// extraMap is the extra compose keys; numbers keep their text
// (json.Number), so that they reach compose as written.
type extraMap map[string]any

// UnmarshalJSON reads a mapping, keeping the text of numbers.
func (m *extraMap) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("extra must be a mapping")
	}
	*m = v
	return nil
}

// forbiddenExtra are compose keys the module owns; extra may not set them.
var forbiddenExtra = []string{"container_name", "env_file", "image", "labels", "ports"}

func decodeParams(raw json.RawMessage) (Params, error) {
	var p Params
	p.Replicas = 1
	p.Drain.Wait = duration(10 * time.Second)
	p.StopGrace = duration(10 * time.Second)
	p.Rollout.Strategy = "rolling"
	p.Rollout.Timeout = duration(120 * time.Second)
	p.Rollout.Settle = duration(5 * time.Second)
	p.KeepImages = 3
	if err := checkDurations(raw); err != nil {
		return Params{}, fmt.Errorf("invalid params: %w", err)
	}
	if err := module.DecodeParams(raw, &p); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return Params{}, fmt.Errorf("invalid params: %s must be %s", typeErr.Field, kindName(typeErr.Type))
		}
		return Params{}, err
	}
	if err := p.validate(); err != nil {
		return Params{}, fmt.Errorf("invalid params: %w", err)
	}
	if h := p.Healthcheck; h != nil {
		if h.Interval == 0 {
			h.Interval = duration(5 * time.Second)
		}
		if h.Timeout == 0 {
			h.Timeout = duration(3 * time.Second)
		}
		if h.Retries == 0 {
			h.Retries = 3
		}
	}
	return p, nil
}

// kindName words a Go type for a person: "an integer", not "int".
func kindName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Int, reflect.Int64, reflect.Int32:
		return "an integer"
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice:
		return "a list"
	}
	return "a mapping"
}

func (p Params) validate() error {
	if p.Port < 0 || p.Port > 65535 {
		return fmt.Errorf("port must be between 0 and 65535")
	}
	if p.Replicas < 1 {
		return fmt.Errorf("replicas must be at least 1")
	}
	if p.KeepImages < 0 {
		return fmt.Errorf("keep_images must not be negative")
	}
	if p.Rollout.Timeout <= 0 {
		return fmt.Errorf("rollout.timeout must be positive")
	}
	if s := p.Rollout.Strategy; s != "rolling" && s != "recreate" {
		return fmt.Errorf("rollout.strategy must be rolling or recreate")
	}
	if h := p.Healthcheck; h != nil {
		if len(h.Test) == 0 {
			return fmt.Errorf("healthcheck.test must not be empty")
		}
		if h.Retries < 0 {
			return fmt.Errorf("healthcheck.retries must not be negative")
		}
	}
	return p.validateExtra()
}

func (p Params) validateExtra() error {
	var bad []string
	for _, k := range forbiddenExtra {
		if _, ok := p.Extra[k]; ok {
			bad = append(bad, "extra."+k)
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		return fmt.Errorf("%s: the module sets this key itself", strings.Join(bad, ", "))
	}
	return nil
}

// durationSchema is a non-negative Go duration string ("10s", "1h30m", "0").
const durationSchema = `{"type": "string", "pattern": "^(0|(([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(ns|us|µs|ms|s|m|h))+)$"}`

// positiveDurationSchema is a durationSchema with a digit other than 0.
const positiveDurationSchema = `{"allOf": [` + durationSchema + `, {"pattern": "[1-9]"}]}`

// paramsSchema is the JSON Schema of Params. What it cannot express is
// checked by decodeParams and render only: an integer written as 2.0 or 3e3
// and an env name that collides with the variable of a secret.
var paramsSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "port": {"type": "integer", "minimum": 0, "maximum": 65535},
    "replicas": {"type": "integer", "minimum": 1},
    "env": {
      "type": "object",
      "propertyNames": {"pattern": "^[A-Za-z_][A-Za-z0-9_]*$"},
      "additionalProperties": {
        "anyOf": [{"type": "string", "pattern": "^[^\\r\\n]*$"}, {"type": ["number", "boolean"]}]
      }
    },
    "volumes": {"type": "array", "items": {"type": "string"}},
    "networks": {"type": "array", "items": {"type": "string"}},
    "labels": {"type": "object", "additionalProperties": {"type": "string"}},
    "healthcheck": {
      "type": "object",
      "additionalProperties": false,
      "required": ["test"],
      "properties": {
        "test": {"type": "array", "items": {"type": "string"}, "minItems": 1},
        "interval": ` + durationSchema + `,
        "timeout": ` + durationSchema + `,
        "retries": {"type": "integer", "minimum": 0},
        "start_period": ` + durationSchema + `
      }
    },
    "drain": {
      "type": "object",
      "additionalProperties": false,
      "properties": {"command": {"type": "string"}, "wait": ` + durationSchema + `}
    },
    "stop_grace": ` + durationSchema + `,
    "rollout": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "strategy": {"enum": ["rolling", "recreate"]},
        "timeout": ` + positiveDurationSchema + `,
        "settle": ` + durationSchema + `
      }
    },
    "keep_images": {"type": "integer", "minimum": 0},
    "extra": {
      "type": "object",
      "properties": {"container_name": false, "env_file": false, "image": false, "labels": false, "ports": false}
    }
  }
}`)

// durationKeys are the params holding a duration, by path.
var durationKeys = [][]string{
	{"stop_grace"},
	{"drain", "wait"},
	{"rollout", "timeout"},
	{"rollout", "settle"},
	{"healthcheck", "interval"},
	{"healthcheck", "timeout"},
	{"healthcheck", "start_period"},
}

// checkDurations names the key of a malformed duration, which the JSON
// decoder would report without a path.
func checkDurations(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil // the real decode reports it
	}
	for _, path := range durationKeys {
		cur := doc
		var leaf json.RawMessage
		for i, k := range path {
			v, ok := cur[k]
			if !ok {
				break
			}
			if i == len(path)-1 {
				leaf = v
				break
			}
			var next map[string]json.RawMessage
			if json.Unmarshal(v, &next) != nil {
				break
			}
			cur = next
		}
		if leaf == nil {
			continue
		}
		var d duration
		if err := d.UnmarshalJSON(leaf); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(path, "."), err)
		}
	}
	return nil
}
