package module

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files of testdata")

// wireMessages is every message of protocol 1 with every field set.
func wireMessages() map[string]any {
	artifact := Artifact{
		Ref:      "registry.example.com/shop/api",
		Version:  "14",
		Revision: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
		Digest:   "sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec",
	}
	return map[string]any{
		"request": &Request{
			Protocol: 1, Product: "shop", Environment: "prod", Service: "api", Slot: "14",
			Artifact:   artifact,
			Params:     json.RawMessage(`{"port":3000,"replicas":2}`),
			Dir:        "/var/lib/onedeploy/shop/prod/api",
			SecretsDir: "/var/lib/onedeploy/shop/prod/api/secrets",
			Secrets:    map[string]int{"db_password": 3},
			TimeoutMS:  420000,
		},
		"description": &Description{
			Protocol: 1, Name: "docker", Version: "0.1.0", Description: "Runs a service",
			ParamsSchema: json.RawMessage(`{"type":"object"}`), Slots: true,
		},
		"check-response": &CheckResponse{
			Artifact: &artifact, Missing: true, Downtime: true, ReleaseTimeoutMS: 345000,
			Warnings: []string{"a warning"}, Error: &Error{Message: "an error"},
		},
		"response": &Response{
			Changed: true, Serves: ServesPrevious, ConfigHash: "726604c8f069e655",
			Error: &Error{Message: "an error"},
		},
		"status-response": &StatusResponse{
			Present: true, Version: "14", Revision: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
			ConfigHash: "726604c8f069e655", InProgress: true, Wanted: 2, Serving: 1, Converged: true,
			Instances: []Instance{{
				ID: "f674599b51e0", Name: "shop_prod_api-app-1", Version: "14", ConfigHash: "726604c8f069e655",
				State: "running", Health: "healthy", Serving: true,
				StartedAt: time.Date(2026, 12, 3, 5, 12, 20, 442660321, time.UTC), Restarts: 1,
			}},
			Error: &Error{Message: "an error"},
		},
	}
}

// TestWireFormat pins the JSON of protocol 1: a changed tag or type fails
// here. go test ./pkg/module -run TestWireFormat -update rewrites the files.
func TestWireFormat(t *testing.T) {
	for name, msg := range wireMessages() {
		got, err := json.Marshal(msg) // as on the wire
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		path := filepath.Join("testdata", name+".json")
		if *update {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the JSON changed:\n%s\nwant\n%s", name, got, want)
		}
		back := reflect.New(reflect.TypeOf(msg).Elem()).Interface()
		if err := json.Unmarshal(want, back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back, msg) {
			t.Errorf("%s: decoded %+v, want %+v", name, back, msg)
		}
	}
}
