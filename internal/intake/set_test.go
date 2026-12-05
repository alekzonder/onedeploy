package intake

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
)

func TestKeyIgnoresCommitsAndMarks(t *testing.T) {
	a := &Set{Description: Image{Ref: "r.example/c/d", Version: "4"},
		Images: []Image{{Ref: "r.example/c/api", Version: "15"}, {Ref: "r.example/c/web", Version: "32"}}}
	b := &Set{Description: Image{Ref: "r.example/c/d", Version: "4", Revision: "ffff", Modified: true},
		Images: []Image{{Ref: "r.example/c/api", Version: "15", Revision: "a1b2c3d", Modified: true}, {Ref: "r.example/c/web", Version: "32"}},
		State:  SetWaiting, Reason: "whatever"}
	want := "description=4\nr.example/c/api=15\nr.example/c/web=32"
	if a.Key() != want || b.Key() != want {
		t.Errorf("keys %q %q, want %q", a.Key(), b.Key(), want)
	}
	c := &Set{Description: Image{Ref: "r.example/c/d", Version: "4"},
		Images: []Image{{Ref: "r.example/c/api", Version: "16"}, {Ref: "r.example/c/web", Version: "32"}}}
	if c.Key() == want {
		t.Error("another version gives the same key")
	}
}

// readyRelease reads the ready set of the fixture and makes its release.
func readyRelease(t *testing.T) (*fixture, *Set, *release.Release) {
	t.Helper()
	f := newFixture(t)
	f.ready()
	set := f.read(NewReader(f.source()))
	rel, err := set.Release(time.Date(2026, 12, 5, 13, 4, 5, 999, time.FixedZone("MSK", 3*3600)), "a1b2c3d", "fix login")
	if err != nil {
		t.Fatal(err)
	}
	return f, set, rel
}

func TestKeyOf(t *testing.T) {
	_, set, rel := readyRelease(t)
	if KeyOf(rel) != set.Key() {
		t.Errorf("KeyOf = %q, want %q", KeyOf(rel), set.Key())
	}
	pushed := *rel
	pushed.Description = nil
	if got := KeyOf(&pushed); got == set.Key() || !strings.HasPrefix(got, "description=\n") {
		t.Errorf("KeyOf of a release without description = %q", got)
	}
	if got := KeyOf(&release.Release{}); got != "description=" {
		t.Errorf("KeyOf of an empty release = %q", got)
	}
}

func TestSetRelease(t *testing.T) {
	f, set, rel := readyRelease(t)
	doc, err := rel.YAML()
	if err != nil {
		t.Fatal(err)
	}
	back, err := release.Parse(doc)
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, doc)
	}
	if back.Format != release.Format || back.Product != "crafter" || back.Revision != "a1b2c3d" || back.Subject != "fix login" {
		t.Errorf("release = %+v", back)
	}
	if want := time.Date(2026, 12, 5, 10, 4, 5, 0, time.UTC); !back.Created.Equal(want) || back.Created.Location() != time.UTC ||
		!strings.Contains(string(doc), "created: 2026-12-05T10:04:05Z\n") {
		t.Errorf("created = %v\n%s", back.Created, doc)
	}
	if *back.Description != (release.Description{Ref: f.desc, Version: "4"}) {
		t.Errorf("description = %+v", back.Description)
	}
	want := map[string]release.Artifact{f.api: {Version: "15", Revision: "a1b2c3d", Modified: true}, f.web: {Version: "32"}}
	if len(back.Artifacts) != 2 || back.Artifacts[f.api] != want[f.api] || back.Artifacts[f.web] != want[f.web] {
		t.Errorf("artifacts = %+v", back.Artifacts)
	}
	if back.Spec == nil || len(back.Spec.Services) != 2 {
		t.Errorf("spec = %+v", back.Spec)
	}

	// Revision and subject may be empty.
	rel, err = set.Release(time.Now(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if doc, err = rel.YAML(); err != nil {
		t.Fatal(err)
	}
	if _, err := release.Parse(doc); err != nil || strings.Contains(string(doc), "subject") {
		t.Errorf("without revision and subject: %v\n%s", err, doc)
	}

	// A set that is not ready makes no release.
	f.reg.Untag(webRepo, "latest")
	waiting, err := NewReader(f.source()).Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waiting.Release(time.Now(), "", ""); err == nil {
		t.Error("a waiting set made a release")
	}
}
