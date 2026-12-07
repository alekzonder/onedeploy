package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/schema"
	"github.com/alekzonder/onedeploy/internal/spec"
)

func TestDecodeDefaults(t *testing.T) {
	p, err := decodeParams(json.RawMessage(`{"port": 3000}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Port != 3000 || p.Replicas != 1 || p.KeepImages != 3 {
		t.Errorf("unexpected scalars: %+v", p)
	}
	if time.Duration(p.Drain.Wait) != 10*time.Second || time.Duration(p.StopGrace) != 10*time.Second {
		t.Errorf("drain %v stop_grace %v", p.Drain.Wait, p.StopGrace)
	}
	if p.Rollout.Strategy != "rolling" || time.Duration(p.Rollout.Timeout) != 120*time.Second || time.Duration(p.Rollout.Settle) != 5*time.Second {
		t.Errorf("rollout %+v", p.Rollout)
	}
	if p.Healthcheck != nil {
		t.Errorf("healthcheck must be nil")
	}
	p, err = decodeParams(json.RawMessage(`{"stop_grace": null}`))
	if err != nil || time.Duration(p.StopGrace) != 10*time.Second {
		t.Fatalf("null duration: %v %v", p.StopGrace, err)
	}
	p, err = decodeParams(nil)
	if err != nil || p.Replicas != 1 {
		t.Fatalf("empty params: %+v %v", p, err)
	}
	p, err = decodeParams(json.RawMessage(`{"healthcheck": {"test": ["CMD", "true"], "start_period": "20s"}}`))
	if err != nil {
		t.Fatal(err)
	}
	h := p.Healthcheck
	if time.Duration(h.Interval) != 5*time.Second || time.Duration(h.Timeout) != 3*time.Second || h.Retries != 3 || time.Duration(h.StartPeriod) != 20*time.Second {
		t.Errorf("healthcheck %+v", h)
	}
}

func TestDecodeRejects(t *testing.T) {
	cases := map[string]struct{ raw, want string }{
		"replicas":    {`{"replicas": 0}`, "replicas"},
		"strategy":    {`{"rollout": {"strategy": "blue"}}`, "rollout.strategy"},
		"unknown key": {`{"prot": 1}`, "prot"},
		"ports":       {`{"extra": {"ports": ["80:80"]}}`, "extra.ports"},
		"image":       {`{"extra": {"image": "x"}}`, "extra.image"},
		"duration":    {`{"stop_grace": "-1s"}`, "stop_grace"},
		"bad dur":     {`{"drain": {"wait": 5}}`, "wait"},
		"keep":        {`{"keep_images": -1}`, "keep_images"},
		"no test":     {`{"healthcheck": {"interval": "1s"}}`, "healthcheck.test"},
	}
	for name, c := range cases {
		_, err := decodeParams(json.RawMessage(c.raw))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v does not name %q", name, err, c.want)
		}
	}
}

func TestDecodePorts(t *testing.T) {
	p, err := decodeParams(json.RawMessage(`{"ports": ["0.0.0.0:443:443", "127.0.0.1:8080:80"], "rollout": {"strategy": "recreate"}}`))
	if err != nil || strings.Join(p.Ports, " ") != "0.0.0.0:443:443 127.0.0.1:8080:80" {
		t.Fatalf("%q %v", p.Ports, err)
	}
	// No ports are no ports, whatever the rollout.
	for _, raw := range []string{`{}`, `{"ports": []}`, `{"ports": null}`, `{"ports": [], "replicas": 3}`} {
		if p, err := decodeParams(json.RawMessage(raw)); err != nil || len(p.Ports) != 0 {
			t.Errorf("%s: %q %v", raw, p.Ports, err)
		}
	}
	for raw, want := range map[string]string{
		`{"ports": ["8080:80"]}`: "invalid params: ports needs rollout.strategy recreate",
		`{"ports": ["8080:80"], "rollout": {"strategy": "recreate"}, "replicas": 2}`:       "invalid params: ports needs replicas 1",
		`{"ports": ["8080:80"], "replicas": 2}`:                                            "invalid params: ports needs rollout.strategy recreate",
		`{"ports": [""], "rollout": {"strategy": "recreate"}}`:                             "invalid params: ports must not contain an empty string",
		`{"ports": "8080:80", "rollout": {"strategy": "recreate"}}`:                        "invalid params: ports must be a list",
		`{"ports": [8080], "rollout": {"strategy": "recreate"}}`:                           "invalid params: ports must be a string",
		`{"extra": {"ports": ["8080:80"]}}`:                                                "invalid params: extra.ports: the module sets this key itself; for ports use the ports param",
		`{"extra": {"ports": ["8080:80"], "image": "x"}}`:                                  "invalid params: extra.image, extra.ports: the module sets this key itself; for ports use the ports param",
		`{"extra": {"image": "x"}, "ports": ["1:1"], "rollout": {"strategy": "recreate"}}`: "invalid params: extra.image: the module sets this key itself",
	} {
		if _, err := decodeParams(json.RawMessage(raw)); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
}

func TestSchemaAcceptsExample(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "onedeploy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"testing", "production"} {
		res, err := f.Resolve(env)
		if err != nil {
			t.Fatal(err)
		}
		for name, r := range res {
			if r.Module != "docker" {
				continue
			}
			if err := schema.Validate(paramsSchema, r.Params); err != nil {
				t.Errorf("%s/%s: %v", env, name, err)
			}
		}
	}
	bad := map[string]any{"prot": 1}
	if err := schema.Validate(paramsSchema, bad); err == nil {
		t.Error("schema accepts an unknown key")
	}
}

// M12: a release that may never wait is refused.
func TestDecodeRefusesZeroRolloutTimeout(t *testing.T) {
	if _, err := decodeParams(json.RawMessage(`{"rollout": {"timeout": "0s"}}`)); err == nil || !strings.Contains(err.Error(), "rollout.timeout") {
		t.Fatalf("%v", err)
	}
}
