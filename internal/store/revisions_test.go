package store

import (
	"os"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/state"
)

func exampleState(t *testing.T) *state.State {
	t.Helper()
	data, err := os.ReadFile("../../examples/state.yaml")
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	st.Revision, st.Source = 0, ""
	return st
}

func TestDesiredBeforeFirstApplyIsNil(t *testing.T) {
	s, _ := openTemp(t)
	if got, err := s.Desired("crafter", "testing"); err != nil || got != nil {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := s.Revision("crafter", "testing", 1); err != nil || got != nil {
		t.Fatalf("%+v %v", got, err)
	}
	if list, err := s.Revisions("crafter", "testing", 0); err != nil || len(list) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestRevisionsAppendAndDesired(t *testing.T) {
	s, _ := openTemp(t)
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	st := exampleState(t)
	r1, err := s.AddRevision(st, "release 1", "alice", 0)
	if err != nil || r1.Number != 1 {
		t.Fatalf("%+v %v", r1, err)
	}
	if st.Revision != 0 || st.Source != "" {
		t.Fatalf("the given state was changed: %d %q", st.Revision, st.Source)
	}
	st2 := exampleState(t)
	st2.Services["dev"] = state.Service{Module: "docker", Artifact: state.Artifact{Ref: "r", Version: "2"}}
	r2, err := s.AddRevision(st2, "manual", "bob", 7)
	if err != nil || r2.Number != 2 || r2.DeploymentID != 7 || r2.By != "bob" || r2.Source != "manual" {
		t.Fatalf("%+v %v", r2, err)
	}
	if !r2.Created.Equal(clock) || r2.ContentHash != st2.ContentHash() || r1.ContentHash == r2.ContentHash {
		t.Errorf("created or hash: %+v", r2)
	}
	d, err := s.Desired("crafter", "testing")
	if err != nil || d == nil || d.Number != 2 {
		t.Fatalf("desired: %+v %v", d, err)
	}
	if d.State == nil || d.State.Revision != 2 || d.State.Source != "manual" || d.State.Services["dev"].Artifact.Version != "2" {
		t.Fatalf("stored state: %+v", d.State)
	}
	got, err := s.Revision("crafter", "testing", 1)
	if err != nil || got == nil || got.State.Revision != 1 || got.State.Source != "release 1" || got.DeploymentID != 0 {
		t.Fatalf("revision 1: %+v %v", got, err)
	}
}

func TestRevisionsListNewestFirst(t *testing.T) {
	s, _ := openTemp(t)
	for i := 0; i < 2; i++ {
		if _, err := s.AddRevision(exampleState(t), "manual", "bob", 0); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.Revisions("crafter", "testing", 0)
	if err != nil || len(list) != 2 || list[0].Number != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list, _ := s.Revisions("crafter", "testing", 1); len(list) != 1 || list[0].Number != 2 {
		t.Fatalf("limit: %+v", list)
	}
}

func TestRevisionNumbersArePerPair(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.AddRevision(exampleState(t), "manual", "bob", 0); err != nil {
		t.Fatal(err)
	}
	other := exampleState(t)
	other.Environment = "production"
	if r, err := s.AddRevision(other, "manual", "bob", 0); err != nil || r.Number != 1 {
		t.Fatalf("other pair: %+v %v", r, err)
	}
}

func TestRevisionKeepsParamsAsWritten(t *testing.T) {
	s, _ := openTemp(t)
	st, err := state.Parse([]byte("format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n    artifact: {ref: r, version: \"1\"}\n    params: {ratio: 0.50, count: 3}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRevision(st, "manual", "bob", 0); err != nil {
		t.Fatal(err)
	}
	got, err := s.Desired("p", "e")
	if err != nil || got == nil {
		t.Fatal(got, err)
	}
	if v := got.State.Services["s"].Params["ratio"]; v.(interface{ String() string }).String() != "0.50" {
		t.Fatalf("ratio %v", v)
	}
	if !got.State.Services["s"].Equal(st.Services["s"]) {
		t.Fatalf("round trip differs: %+v", got.State.Services["s"])
	}
}
