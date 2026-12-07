package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/schema"
)

// paramErrors are the rows of "Errors in params" in docs/modules/docker.md.
type paramError struct {
	example, secret, slot, want string
	schemaSees                  bool
}

var codeRe = regexp.MustCompile("`([^`]*)`")

func docsParamErrors(t *testing.T) []paramError {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "modules", "docker.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "### Errors in params\n")
	if !ok {
		t.Fatal("no section Errors in params")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var rows []paramError
	for _, line := range strings.Split(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 6 || !strings.Contains(cells[2], "`") {
			continue
		}
		example := codeRe.FindAllStringSubmatch(cells[2], -1)
		want := codeRe.FindStringSubmatch(cells[3])
		row := paramError{example: example[0][1], want: want[1], schemaSees: strings.TrimSpace(cells[4]) == "refuses"}
		// The second code of the cell is what the request has besides the
		// params: "with the secret `api_key`" or "in the slot `14`".
		switch {
		case len(example) > 1 && strings.Contains(cells[2], "slot"):
			row.slot = example[1][1]
		case len(example) > 1:
			row.secret = example[1][1]
		}
		rows = append(rows, row)
	}
	if len(rows) < 26 {
		t.Fatalf("only %d rows", len(rows))
	}
	return rows
}

// moduleAndSchema runs params written in YAML through the schema and
// through the module, in a request with the secret and the slot.
func moduleAndSchema(t *testing.T, text, secret, slot string) (schemaErr, moduleErr error) {
	t.Helper()
	var m params.Map
	if err := yaml.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	schemaErr = schema.Validate(paramsSchema, m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	req := testRequest()
	req.Secrets = nil
	req.Slot = slot
	if secret != "" {
		req.Secrets = map[string]int{secret: 1}
	}
	p, moduleErr := decodeParams(raw)
	if moduleErr == nil {
		_, moduleErr = render(req, p)
	}
	return schemaErr, moduleErr
}

// I8: every documented error is the module's, and the schema of validate
// refuses the same params unless the docs say it cannot.
func TestDocumentedParamErrors(t *testing.T) {
	for _, row := range docsParamErrors(t) {
		schemaErr, moduleErr := moduleAndSchema(t, row.example, row.secret, row.slot)
		if moduleErr == nil || moduleErr.Error() != row.want {
			t.Errorf("%s: module says %v, the docs %q", row.example, moduleErr, row.want)
		}
		if row.schemaSees && schemaErr == nil {
			t.Errorf("%s: the schema accepts it", row.example)
		}
		if !row.schemaSees && schemaErr != nil {
			t.Errorf("%s: the docs say the schema cannot see it, it says %v", row.example, schemaErr)
		}
	}
}

func TestGoodParamsPassBoth(t *testing.T) {
	for _, text := range []string{
		`{}`,
		fullParams,
		rollingParams,
		recreateParams,
		`{replicas: 3, port: 0, keep_images: 0, stop_grace: 1m30s, rollout: {timeout: 1h30m, settle: 0s}}`,
		`{drain: {wait: 500ms, command: x}, healthcheck: {test: [NONE], interval: 0s, retries: 0, start_period: 1.5s}}`,
		`{env: {A: "", B_2: 1.50, _C: true, D: "x y $z"}, extra: {init: true, mem_limit: 1073741824, cpus: 0.50}}`,
		portsParams,
		`{ports: ["0.0.0.0:443:443", 127.0.0.1:8080:80, "53:53/udp", "9090"], replicas: 1, rollout: {strategy: recreate, timeout: 30s}}`,
		`{ports: [], replicas: 2}`, // no ports: nothing to refuse
	} {
		schemaErr, moduleErr := moduleAndSchema(t, text, "", "")
		if schemaErr != nil || moduleErr != nil {
			t.Errorf("%s: schema %v, module %v", text, schemaErr, moduleErr)
		}
	}
}

// What the schema says of ports names the param, so that the error of
// validate can be understood without the module.
func TestSchemaRefusesPortsThatCannotBePublished(t *testing.T) {
	for text, want := range map[string]string{
		`{ports: ["8080:80"]}`:                                             "rollout",
		`{ports: ["8080:80"], rollout: {timeout: 30s}}`:                    "/rollout",
		`{ports: ["8080:80"], rollout: {strategy: rolling}}`:               "/rollout/strategy",
		`{ports: ["8080:80"], rollout: {strategy: recreate}, replicas: 2}`: "/replicas",
		`{ports: [""], rollout: {strategy: recreate}}`:                     "/ports/0",
		`{ports: [8080], rollout: {strategy: recreate}}`:                   "/ports/0",
		`{ports: "8080:80", rollout: {strategy: recreate}}`:                "/ports",
	} {
		schemaErr, moduleErr := moduleAndSchema(t, text, "", "")
		if schemaErr == nil || !strings.Contains(schemaErr.Error(), want) {
			t.Errorf("%s: the schema says %v, want %q in it", text, schemaErr, want)
		}
		if moduleErr == nil {
			t.Errorf("%s: the module accepts it", text)
		}
		t.Logf("%s: %v", text, schemaErr)
	}
}
