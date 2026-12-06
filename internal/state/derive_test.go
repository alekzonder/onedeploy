package state

import (
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/release"
)

func exampleRelease(t *testing.T) *release.Release {
	t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := release.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDeriveFromExample(t *testing.T) {
	rel := exampleRelease(t)
	s, err := Derive(rel, 118, "testing", nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Format != Format || s.Product != "crafter" || s.Revision != 0 || s.Source != "release 118" || s.Environment != "testing" {
		t.Fatalf("header: %+v", s)
	}
	if len(s.Services) != 4 {
		t.Fatalf("services: %v", slices.Sorted(maps.Keys(s.Services)))
	}
	dev := s.Services["dev"]
	want := Artifact{Ref: "registry.example.internal/crafter/dev", Version: "14", Revision: rel.Artifacts[devRef].Revision}
	if dev.Artifact != want || dev.Module != "docker" {
		t.Fatalf("dev artifact: %+v", dev)
	}
	if !reflect.DeepEqual(dev.Secrets, Secrets{"db_password": 0}) || dev.Where["role"] != "web" {
		t.Fatalf("dev: %+v", dev)
	}
	if dev.Params["port"] != json.Number("3000") || dev.Params["replicas"] != json.Number("1") {
		t.Fatalf("dev params: %v", dev.Params)
	}
	if redis := s.Services["redis"]; redis.Artifact != (Artifact{Ref: "redis", Version: "7.4"}) {
		t.Fatalf("redis: %+v", redis)
	}
	prod, err := Derive(rel, 118, "production", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(prod.Services) != 2 || prod.Services["dev"].Params["replicas"] != json.Number("2") {
		t.Fatalf("production: %+v", prod.Services)
	}
}

func TestDerivePin(t *testing.T) {
	s, err := Derive(exampleRelease(t), 118, "testing", map[string]string{"dev": "12", "ghost": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if a := s.Services["dev"].Artifact; a.Version != "12" || a.Revision != "" || a.Ref == "" {
		t.Fatalf("dev: %+v", a)
	}
	if _, ok := s.Services["ghost"]; ok {
		t.Fatal("pin created a service")
	}
	if s.Services["probe"].Artifact.Version != "5" {
		t.Fatal("probe changed")
	}
}

func TestDerivePinAppliesToFixedArtifact(t *testing.T) {
	s, err := Derive(exampleRelease(t), 118, "testing", map[string]string{"redis": "7.2"})
	if err != nil {
		t.Fatal(err)
	}
	if a := s.Services["redis"].Artifact; a != (Artifact{Ref: "redis", Version: "7.2"}) {
		t.Fatalf("redis: %+v", a)
	}
}

const (
	devRef   = "registry.example.internal/crafter/dev"
	probeRef = "registry.example.internal/crafter/probe"
)

func TestDeriveTakesTheArtifactOfTheImage(t *testing.T) {
	s, err := Derive(exampleRelease(t), 1, "testing", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Artifact{Ref: probeRef, Version: "5", Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Modified: true}
	if a := s.Services["probe"].Artifact; a != want {
		t.Fatalf("probe: %+v", a)
	}
	if s.Services["probe"].Module != "docker" {
		t.Fatalf("probe module: %q", s.Services["probe"].Module)
	}
}

func TestDerivePinClearsCommitAndMark(t *testing.T) {
	s, err := Derive(exampleRelease(t), 1, "testing", map[string]string{"probe": "3"})
	if err != nil {
		t.Fatal(err)
	}
	if a := s.Services["probe"].Artifact; a != (Artifact{Ref: probeRef, Version: "3"}) {
		t.Fatalf("probe: %+v", a)
	}
}

func TestDeriveMissingArtifact(t *testing.T) {
	rel := exampleRelease(t)
	delete(rel.Artifacts, probeRef)
	_, err := Derive(rel, 1, "testing", nil)
	if err == nil || err.Error() != `service probe: the release has no artifact of registry.example.internal/crafter/probe` {
		t.Fatalf("err: %v", err)
	}
}

func TestDeriveUnknownEnvironmentIsEmpty(t *testing.T) {
	s, err := Derive(exampleRelease(t), 1, "staging", nil)
	if err != nil || len(s.Services) != 0 || s.Environment != "staging" {
		t.Fatalf("%+v %v", s, err)
	}
	if !strings.Contains(s.Source, "1") {
		t.Fatal(s.Source)
	}
}

func TestDeriveCopiesKeepVersions(t *testing.T) {
	rel := exampleRelease(t)
	for env, want := range map[string]int{"testing": 2, "production": 3} {
		s, err := Derive(rel, 1, env, nil)
		if err != nil {
			t.Fatal(err)
		}
		ds := s.Services["dev-static"]
		if ds.KeepVersions != want || ds.Kept != nil || ds.Artifact.Version != "14" {
			t.Errorf("%s: %+v", env, ds)
		}
	}
	s, _ := Derive(rel, 1, "testing", nil)
	if s.Services["dev"].KeepVersions != 0 {
		t.Errorf("dev: %+v", s.Services["dev"])
	}
}
