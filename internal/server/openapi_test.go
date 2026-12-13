package server

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// openAPIDoc decodes the embedded document.
func openAPIDoc(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(openAPIDocument, &doc); err != nil {
		t.Fatalf("the OpenAPI document is not JSON: %v", err)
	}
	return doc
}

func TestOpenAPIListsEveryRoute(t *testing.T) {
	e := newEnv(t)
	var routes []string
	for _, rt := range e.s.routes {
		routes = append(routes, rt.pattern)
	}
	doc := openAPIDoc(t)
	if doc["openapi"] != "3.1.0" {
		t.Errorf("openapi %v", doc["openapi"])
	}
	if info, _ := doc["info"].(map[string]any); info["version"] != "v1" {
		t.Errorf("info %v", doc["info"])
	}
	var documented []string
	for path, item := range doc["paths"].(map[string]any) {
		for method := range item.(map[string]any) {
			switch method {
			case "get", "post", "put", "patch", "delete", "head", "options", "trace":
				documented = append(documented, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(routes)
	slices.Sort(documented)
	for _, r := range routes {
		if !slices.Contains(documented, r) {
			t.Errorf("route %s is not in the document", r)
		}
	}
	for _, d := range documented {
		if !slices.Contains(routes, d) {
			t.Errorf("the document has %s, which is not a route", d)
		}
	}
	if !slices.Contains(routes, "GET /api/v1/openapi.json") || !slices.Contains(routes, "GET /api/v1/audit") {
		t.Errorf("routes %q", routes)
	}
}

// operations calls f with every operation of the document.
func operations(doc map[string]any, f func(name string, op map[string]any)) {
	for path, item := range doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			if m, ok := op.(map[string]any); ok {
				f(strings.ToUpper(method)+" "+path, m)
			}
		}
	}
}

func TestOpenAPIOperations(t *testing.T) {
	e := newEnv(t)
	kinds := map[string][]string{}
	for _, rt := range e.s.routes {
		for _, k := range rt.kinds {
			kinds[rt.pattern] = append(kinds[rt.pattern], string(k))
		}
	}
	operations(openAPIDoc(t), func(name string, op map[string]any) {
		if s, _ := op["summary"].(string); s == "" {
			t.Errorf("%s: no summary", name)
		}
		if _, ok := op["responses"].(map[string]any); !ok {
			t.Errorf("%s: no responses", name)
		}
		var got []string
		for _, k := range op["x-onedeploy-token-kinds"].([]any) {
			got = append(got, k.(string))
		}
		if !slices.Equal(got, kinds[name]) {
			t.Errorf("%s: token kinds %q, the route allows %q", name, got, kinds[name])
		}
		security, _ := op["security"].([]any)
		if len(kinds[name]) == 0 && len(security) != 0 || len(kinds[name]) > 0 && len(security) == 0 {
			t.Errorf("%s: security %v for kinds %q", name, op["security"], kinds[name])
		}
	})
}

func TestOpenAPIRefsResolve(t *testing.T) {
	doc := openAPIDoc(t)
	n := 0
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				n++
				if !resolves(doc, ref) {
					t.Errorf("$ref %q does not resolve", ref)
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(doc)
	if n == 0 {
		t.Error("no $ref at all")
	}
}

// resolves follows a local JSON pointer such as #/components/schemas/Plan.
func resolves(doc map[string]any, ref string) bool {
	return resolve(doc, ref) != nil
}

// resolve is what a local JSON pointer points at; nil when nothing.
func resolve(doc map[string]any, ref string) any {
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	var cur any = doc
	for _, part := range strings.Split(path, "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[part]; !ok {
			return nil
		}
	}
	return cur
}

// TestOpenAPIAgentSchemasAllowUnknownFields: an agent and a master of
// protocol 1 may add optional fields, so no schema of a body of an agent
// route, nested ones included, forbids unknown fields. The walk follows
// every $ref and every subschema (properties, items, additionalProperties,
// oneOf, anyOf, allOf) of the requests and the responses.
func TestOpenAPIAgentSchemasAllowUnknownFields(t *testing.T) {
	doc := openAPIDoc(t)
	seen := map[string]bool{}
	var walk func(where string, v any)
	walk = func(where string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok && !seen[ref] {
				seen[ref] = true
				walk(ref, resolve(doc, ref))
			}
			if ap, ok := x["additionalProperties"].(bool); ok && !ap {
				t.Errorf("%s forbids unknown fields (additionalProperties: false)", where)
			}
			for k, c := range x {
				walk(where+"/"+k, c)
			}
		case []any:
			for i, c := range x {
				walk(fmt.Sprintf("%s/%d", where, i), c)
			}
		}
	}
	n := 0
	operations(doc, func(name string, op map[string]any) {
		if !strings.Contains(name, " /api/v1/agent/") {
			return
		}
		n++
		walk(name+" requestBody", op["requestBody"])
		walk(name+" responses", op["responses"])
	})
	if n != 5 {
		t.Errorf("%d agent routes", n)
	}
	for _, name := range []string{"Hello", "HelloResult", "Pair", "ModuleDescription", "Task", "SecretRef", "Service", "TaskResult",
		"CheckResponse", "StatusResponse", "ModuleError", "StatusReport", "Error"} {
		if !seen["#/components/schemas/"+name] {
			t.Errorf("schema %s was not reached from the agent routes", name)
		}
	}
}

// jsonFields are the JSON names of the fields of a struct type.
func jsonFields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			name = f.Name
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestOpenAPISchemasMatchTheTypes(t *testing.T) {
	schemas := openAPIDoc(t)["components"].(map[string]any)["schemas"].(map[string]any)
	types := map[string]any{
		"Plan": api.Plan{}, "Action": api.Action{}, "Check": api.Check{}, "Deployment": api.Deployment{},
		"Recovery": api.Recovery{}, "Attempt": api.Attempt{}, "UnitProgress": api.UnitProgress{}, "RetryPolicy": api.RetryPolicy{},
		"Step": api.Step{}, "Agent": api.Agent{}, "ServiceStatus": api.ServiceStatus{}, "AuditEntry": api.AuditEntry{},
		"Task": api.Task{}, "TaskResult": api.TaskResult{}, "SecretRef": api.SecretRef{},
		"Pair": api.Pair{}, "Hello": api.Hello{}, "HelloResult": api.HelloResult{}, "LogLine": api.LogLine{},
		"LogBatch": api.LogBatch{}, "StatusReport": api.StatusReport{}, "DeploymentLogLine": api.DeploymentLogLine{},
		"DeploymentLog": api.DeploymentLog{}, "Error": api.Error{}, "PushResult": api.PushResult{}, "CheckResult": api.CheckResult{}, "BuildReportResult": api.BuildReportResult{},
		"NextRelease": api.NextRelease{}, "NextImage": api.NextImage{}, "CreateRequest": api.CreateRequest{}, "CreatedRelease": api.CreatedRelease{},
		"Release": api.Release{}, "PlanRequest": api.PlanRequest{}, "NothingToChange": api.NothingToChange{},
		"Revision": api.Revision{}, "EnvironmentStatus": api.EnvironmentStatus{}, "AgentSync": api.AgentSync{},
		"ServiceSync": api.ServiceSync{}, "LeftService": api.LeftService{},
		"Hold": api.Hold{}, "Pin": api.Pin{}, "PinRequest": api.PinRequest{}, "UnpinResult": api.UnpinResult{},
		"HoldRequest": api.HoldRequest{}, "HoldResult": api.HoldResult{}, "ResumeRequest": api.ResumeRequest{},
		"ResumeResult": api.ResumeResult{},
		"State":        state.State{}, "Service": state.Service{}, "Artifact": state.Artifact{}, "Kept": state.Kept{},
		"ModuleDescription": module.Description{}, "ModuleArtifact": module.Artifact{}, "ModuleError": module.Error{},
		"CheckResponse": module.CheckResponse{}, "StatusResponse": module.StatusResponse{}, "Instance": module.Instance{},
	}
	for name, v := range types {
		schema, ok := schemas[name].(map[string]any)
		if !ok {
			t.Errorf("components.schemas has no %s", name)
			continue
		}
		props, _ := schema["properties"].(map[string]any)
		var documented []string
		for p := range props {
			documented = append(documented, p)
		}
		slices.Sort(documented)
		if fields := jsonFields(reflect.TypeOf(v)); !slices.Equal(documented, fields) {
			t.Errorf("schema %s has properties %q, the type has %q", name, documented, fields)
		}
	}
}

func TestOpenAPIIsServedWithoutAToken(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("GET", "/api/v1/openapi.json", "", nil)
	if code != 200 || string(body) != string(openAPIDocument) {
		t.Fatalf("%d %.200s", code, body)
	}
	if code, _ := e.do("GET", "/api/v1/openapi.json", e.agent, nil); code != 200 {
		t.Errorf("with a token: %d", code)
	}
	entries, err := e.st.AuditEntries("", "", 0)
	if err != nil || len(entries) != 0 {
		t.Errorf("audited: %+v %v", entries, err)
	}
}

// TestOpenAPIAgentRoutesCarryTheSession: every agent route but the hello
// documents the session header, and all of them the 409.
func TestOpenAPIAgentRoutesCarryTheSession(t *testing.T) {
	doc := openAPIDoc(t)
	n := 0
	operations(doc, func(name string, op map[string]any) {
		if !strings.Contains(name, " /api/v1/agent/") {
			return
		}
		n++
		if _, ok := op["responses"].(map[string]any)["409"]; !ok {
			t.Errorf("%s: no 409", name)
		}
		hasSession := false
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			if p.(map[string]any)["$ref"] == "#/components/parameters/Session" {
				hasSession = true
			}
		}
		if hasSession != (name != "POST /api/v1/agent/hello") {
			t.Errorf("%s: session header %v", name, hasSession)
		}
	})
	if n != 5 {
		t.Errorf("%d agent routes", n)
	}
	header := doc["components"].(map[string]any)["parameters"].(map[string]any)["Session"].(map[string]any)
	if header["name"] != api.SessionHeader || header["in"] != "header" {
		t.Errorf("%v", header)
	}
}

// TestOpenAPIOptionalInputs: what a request may leave out is not required,
// and a default is a value of its schema.
func TestOpenAPIOptionalInputs(t *testing.T) {
	doc := openAPIDoc(t)
	pr := doc["components"].(map[string]any)["schemas"].(map[string]any)["PlanRequest"].(map[string]any)
	if req, _ := pr["required"].([]any); slices.Contains(req, any("source")) {
		t.Errorf("PlanRequest requires source: %v", req)
	}
	op := doc["paths"].(map[string]any)["/api/v1/agent/tasks"].(map[string]any)["get"].(map[string]any)
	for _, p := range op["parameters"].([]any) {
		m := p.(map[string]any)
		if m["name"] != "wait" {
			continue
		}
		if _, ok := m["schema"].(map[string]any)["default"]; ok {
			t.Errorf("wait has a default: %v", m["schema"])
		}
	}
}
