package store

import (
	"errors"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/pkg/module"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func hello(name string) api.Hello {
	return api.Hello{
		Name: name, Version: "1.0", Serves: []api.Pair{{Product: "shop", Environment: "prod"}},
		Labels:  map[string]string{"zone": "a"},
		Modules: []module.Description{{Protocol: 1, Name: "docker", Version: "1"}},
	}
}

func TestUpsertAgentKeepsDisabled(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.UpsertAgent(hello("a1"), t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentDisabled("a1", true); err != nil {
		t.Fatal(err)
	}
	h := hello("a1")
	h.Version = "2.0"
	h.Labels = map[string]string{"zone": "b"}
	if err := s.UpsertAgent(h, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	agents, err := s.Agents()
	if err != nil || len(agents) != 1 {
		t.Fatalf("%v %v", agents, err)
	}
	a := agents[0]
	if !a.Disabled || a.Version != "2.0" || a.Labels["zone"] != "b" || a.Online {
		t.Errorf("%+v", a)
	}
	if !a.Registered.Equal(t0) || !a.LastSeen.Equal(t0.Add(time.Hour)) {
		t.Errorf("registered %v last seen %v", a.Registered, a.LastSeen)
	}
	if len(a.Serves) != 1 || len(a.Modules) != 1 || a.Modules[0].Name != "docker" {
		t.Errorf("%+v", a)
	}
}

func TestTouchAgentAndDisableUnknown(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.UpsertAgent(hello("a1"), t0); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchAgent("a1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	agents, _ := s.Agents()
	if !agents[0].LastSeen.Equal(t0.Add(time.Minute)) {
		t.Errorf("%v", agents[0].LastSeen)
	}
	if err := s.SetAgentDisabled("nope", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
}

func svc(product, env, name, mod string) api.ServiceStatus {
	return api.ServiceStatus{Product: product, Environment: env, Service: name, Module: mod, At: t0,
		Status: module.StatusResponse{Present: true, Wanted: 1}}
}

func TestReplaceAgentServices(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []string{"a1", "a2"} {
		if err := s.UpsertAgent(hello(n), t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ReplaceAgentServices("a1", []api.ServiceStatus{svc("shop", "prod", "web", "docker"), svc("shop", "prod", "db", "docker"), svc("blog", "prod", "web", "docker")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceAgentServices("a2", []api.ServiceStatus{svc("shop", "prod", "web", "docker")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceAgentServices("a1", []api.ServiceStatus{svc("shop", "prod", "web", "other")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentServices("shop", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if len(got["a1"]) != 1 || got["a1"][0].Module != "other" || got["a1"][0].Released != nil || !got["a1"][0].Status.Present {
		t.Errorf("a1: %+v", got["a1"])
	}
	if len(got["a2"]) != 1 {
		t.Errorf("a2: %+v", got["a2"])
	}
	other, _ := s.AgentServices("blog", "prod")
	if len(other) != 0 {
		t.Errorf("blog should be replaced away: %+v", other)
	}
}

func TestDeleteAgentRemovesServices(t *testing.T) {
	s, _ := openTemp(t)
	_ = s.UpsertAgent(hello("a1"), t0)
	_ = s.ReplaceAgentServices("a1", []api.ServiceStatus{svc("shop", "prod", "web", "docker")})
	if err := s.DeleteAgent("a1"); err != nil {
		t.Fatal(err)
	}
	agents, _ := s.Agents()
	got, _ := s.AgentServices("shop", "prod")
	if len(agents) != 0 || len(got) != 0 {
		t.Errorf("%v %v", agents, got)
	}
}

func TestAgentByName(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.UpsertAgent(hello("a1"), t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentDisabled("a1", true); err != nil {
		t.Fatal(err)
	}
	a, err := s.Agent("a1")
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "a1" || !a.Disabled || !a.LastSeen.Equal(t0) || len(a.Serves) != 1 || a.Labels["zone"] != "a" {
		t.Fatalf("%+v", a)
	}
	if _, err := s.Agent("nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestAgentTimesKeepSubSeconds(t *testing.T) {
	s, _ := openTemp(t)
	reg := t0.Add(123456789 * time.Nanosecond)
	if err := s.UpsertAgent(hello("a1"), reg); err != nil {
		t.Fatal(err)
	}
	seen := t0.Add(1500 * time.Millisecond)
	if err := s.TouchAgent("a1", seen); err != nil {
		t.Fatal(err)
	}
	a, err := s.Agent("a1")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Registered.Equal(reg) || !a.LastSeen.Equal(seen) {
		t.Errorf("registered %v last seen %v", a.Registered, a.LastSeen)
	}
	// A row written with whole seconds (before this change) is still read.
	if _, err := s.db.Exec(`UPDATE agents SET registered = ?, last_seen = ? WHERE name = ?`,
		"2026-12-03T10:00:00Z", "2026-12-03T10:00:01Z", "a1"); err != nil {
		t.Fatal(err)
	}
	a, err = s.Agent("a1")
	if err != nil || !a.Registered.Equal(t0) || !a.LastSeen.Equal(t0.Add(time.Second)) {
		t.Errorf("whole seconds: %+v %v", a, err)
	}
}

func TestSessions(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.TouchSession("a1", "s1", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown agent: %v", err)
	}
	h := hello("a1")
	h.Instance = "i1"
	if err := s.RegisterAgent(h, "s1", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSession("a1", "s1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"s0", ""} {
		if err := s.TouchSession("a1", other, t0.Add(time.Hour)); !errors.Is(err, ErrStaleSession) {
			t.Errorf("session %q: %v", other, err)
		}
	}
	r, err := s.AgentSession("a1")
	if err != nil || r.Instance != "i1" || r.Session != "s1" || !r.LastSeen.Equal(t0.Add(time.Minute)) {
		t.Errorf("%+v %v", r, err)
	}
}

func TestAgentServicesKeepSlotsApart(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.UpsertAgent(hello("a1"), t0); err != nil {
		t.Fatal(err)
	}
	var in []api.ServiceStatus
	for _, slot := range []string{"8", "", "7"} {
		x := svc("shop", "prod", "web", "docker")
		x.Slot = slot
		x.Released = &state.Service{Artifact: state.Artifact{Version: "v" + slot}}
		in = append(in, x)
	}
	if err := s.ReplaceAgentServices("a1", in); err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentServices("shop", "prod")
	if err != nil || len(got["a1"]) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, slot := range []string{"", "7", "8"} {
		x := got["a1"][i]
		if x.Slot != slot || x.Released == nil || x.Released.Artifact.Version != "v"+slot {
			t.Errorf("row %d: %+v", i, x)
		}
	}
}

func TestNoteReleased(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.UpsertAgent(hello("a1"), t0); err != nil {
		t.Fatal(err)
	}
	old := svc("shop", "prod", "static", "docker")
	old.Slot = "7"
	old.Released = &state.Service{Module: "docker", Artifact: state.Artifact{Version: "7"}}
	if err := s.ReplaceAgentServices("a1", []api.ServiceStatus{old}); err != nil {
		t.Fatal(err)
	}
	v8 := &state.Service{Module: "docker", Artifact: state.Artifact{Version: "8"}}
	if err := s.NoteReleased("a1", "shop", "prod", "static", "8", v8); err != nil {
		t.Fatal(err)
	}
	v7 := &state.Service{Module: "other", Artifact: state.Artifact{Version: "7", Revision: "abc"}}
	if err := s.NoteReleased("a1", "shop", "prod", "static", "7", v7); err != nil {
		t.Fatal(err)
	}
	if err := s.NoteReleased("nope", "shop", "prod", "static", "8", v8); err != nil {
		t.Errorf("an unknown agent: %v", err)
	}
	got, err := s.AgentServices("shop", "prod")
	if err != nil || len(got) != 1 || len(got["a1"]) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	seven, eight := got["a1"][0], got["a1"][1]
	if seven.Slot != "7" || seven.Module != "other" || seven.Released == nil || seven.Released.Artifact.Revision != "abc" ||
		!seven.Status.Present || seven.Status.Wanted != 1 {
		t.Errorf("an existing row keeps its status and gets the new released: %+v", seven)
	}
	if eight.Slot != "8" || eight.Service != "static" || eight.Module != "docker" || eight.Released == nil ||
		eight.Released.Artifact.Version != "8" || eight.Status.Present || eight.Status.Wanted != 0 || eight.StatusError != "" {
		t.Errorf("a new row: %+v", eight)
	}
}
