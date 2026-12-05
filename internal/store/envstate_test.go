package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func TestOpenRejectsVersion5(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 5`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path)
	if err == nil || !strings.Contains(err.Error(), "the schema version is 5, this program knows up to 4: use a newer onedeploy") {
		t.Fatalf("err=%v", err)
	}
}

func TestPins(t *testing.T) {
	s, _ := openTemp(t)
	pins, err := s.Pins("shop", "prod")
	if err != nil || pins == nil || len(pins) != 0 {
		t.Fatalf("%#v %v", pins, err)
	}
	for _, c := range [][3]string{{"web", "1.0", "alice"}, {"db", "2.0", "bob"}, {"web", "1.1", "carol"}} {
		if err := s.SetPin("shop", "prod", c[0], c[1], c[2]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetPin("shop", "stage", "web", "9", "x"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Pins("shop", "prod")
	if want := map[string]string{"web": "1.1", "db": "2.0"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v %v", got, err)
	}
	var by string
	if err := s.db.QueryRow(`SELECT by_name FROM pins WHERE product='shop' AND environment='prod' AND service='web'`).Scan(&by); err != nil || by != "carol" {
		t.Errorf("by=%q %v", by, err)
	}
	if ok, err := s.DeletePin("shop", "prod", "web"); err != nil || !ok {
		t.Errorf("%v %v", ok, err)
	}
	if ok, err := s.DeletePin("shop", "prod", "web"); err != nil || ok {
		t.Errorf("second delete: %v %v", ok, err)
	}
	if got, _ := s.Pins("shop", "prod"); !reflect.DeepEqual(got, map[string]string{"db": "2.0"}) {
		t.Errorf("%v", got)
	}
	if got, _ := s.Pins("shop", "stage"); len(got) != 1 {
		t.Errorf("another pair changed: %v", got)
	}
}

func TestEnvStateAbsentRow(t *testing.T) {
	s, _ := openTemp(t)
	got, err := s.EnvState("shop", "prod")
	if err != nil || got != (EnvState{}) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestHold(t *testing.T) {
	s, _ := openTemp(t)
	// The row is absent: setting hold creates it.
	if err := s.SetHold("shop", "prod", true, "alice", "manual apply"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.EnvState("shop", "prod")
	if !got.Hold || got.HoldBy != "alice" || got.HoldReason != "manual apply" {
		t.Fatalf("%+v", got)
	}
	// The first holder stays.
	if err := s.SetHold("shop", "prod", true, "bob", "again"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.EnvState("shop", "prod")
	if !got.Hold || got.HoldBy != "alice" || got.HoldReason != "manual apply" {
		t.Fatalf("second hold overwrote: %+v", got)
	}
	// Another pair is untouched.
	if other, _ := s.EnvState("shop", "stage"); other != (EnvState{}) {
		t.Errorf("%+v", other)
	}
	if err := s.SetHold("shop", "prod", false, "bob", "ignored"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.EnvState("shop", "prod"); got != (EnvState{}) {
		t.Fatalf("not cleared: %+v", got)
	}
	// Clearing a hold of an absent row is not an error.
	if err := s.SetHold("shop", "none", false, "x", ""); err != nil {
		t.Fatal(err)
	}
}

func TestPutOnHold(t *testing.T) {
	s, _ := openTemp(t)
	got, set, err := s.PutOnHold("shop", "prod", "alice", "first")
	if err != nil || !set || got != (Hold{By: "alice", Reason: "first"}) {
		t.Fatalf("%+v %v %v", got, set, err)
	}
	// On hold already: the first holder and reason come back, unchanged.
	got, set, err = s.PutOnHold("shop", "prod", "bob", "second")
	if err != nil || set || got != (Hold{By: "alice", Reason: "first"}) {
		t.Fatalf("again: %+v %v %v", got, set, err)
	}
	if st, _ := s.EnvState("shop", "prod"); st.HoldBy != "alice" || st.HoldReason != "first" {
		t.Errorf("%+v", st)
	}
}

func TestHoldAndDesiredRevisionDoNotDisturbEachOther(t *testing.T) {
	s, _ := openTemp(t)
	st := &state.State{Format: 1, Product: "shop", Environment: "prod", Services: map[string]state.Service{"web": planService()}}
	if _, err := s.AddRevision(st, "manual", "x", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHold("shop", "prod", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Desired("shop", "prod"); err != nil || d.Number != 1 {
		t.Fatalf("hold disturbed the desired revision: %+v %v", d, err)
	}
	if _, err := s.AddRevision(st, "manual", "x", 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.EnvState("shop", "prod"); !got.Hold || got.HoldBy != "alice" || got.HoldReason != "r" {
		t.Fatalf("recording a revision disturbed hold: %+v", got)
	}
	if d, _ := s.Desired("shop", "prod"); d.Number != 2 {
		t.Fatalf("%+v", d)
	}
	if err := s.SetVerifiedRelease("shop", "prod", 4); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAutoAttempt("shop", "prod", AutoAttempt{TargetHash: "h", Outcome: "applied", Agents: "a1", Notified: true}); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Desired("shop", "prod"); err != nil || d.Number != 2 {
		t.Fatalf("%+v %v", d, err)
	}
	if got, _ := s.EnvState("shop", "prod"); !got.Hold || got.VerifiedRelease != 4 || got.AutoOutcome != "applied" {
		t.Fatalf("%+v", got)
	}
}

func TestVerifiedReleaseOnlyGrows(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []int{5, 3, 5, 7, 0} {
		if err := s.SetVerifiedRelease("shop", "prod", n); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.EnvState("shop", "prod"); got.VerifiedRelease != 7 {
		t.Fatalf("%+v", got)
	}
}

func TestAutoAttempt(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.SetAutoAttempt("shop", "prod", AutoAttempt{TargetHash: "h1", Outcome: "plan-failed", Agents: "a1,a2", TargetRelease: 7, Notified: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.EnvState("shop", "prod")
	if got.AutoTargetHash != "h1" || got.AutoOutcome != "plan-failed" || got.AutoAgents != "a1,a2" || !got.AutoNotified || got.AutoTargetRelease != 7 {
		t.Fatalf("%+v", got)
	}
	if err := s.SetAutoAttempt("shop", "prod", AutoAttempt{TargetHash: "h2", Outcome: "waiting", Agents: "a1"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.EnvState("shop", "prod")
	want := EnvState{AutoTargetHash: "h2", AutoOutcome: "waiting", AutoAgents: "a1"}
	if got != want {
		t.Fatalf("%+v", got)
	}
}

func TestPlanAutoRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	auto, err := s.AddPlan(&api.Plan{Product: "shop", Environment: "prod", Source: "auto", Status: "ready", By: "x", Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	manual := addPlan(t, s, "shop", "prod", "ready", 0)
	if p, err := s.Plan(auto); err != nil || !p.Auto {
		t.Errorf("%+v %v", p, err)
	}
	if p, _ := s.Plan(manual); p.Auto {
		t.Errorf("%+v", p)
	}
	all, err := s.Plans("shop", "prod", 0)
	if err != nil || len(all) != 2 || all[0].ID != manual || all[0].Auto || all[1].ID != auto || !all[1].Auto {
		t.Errorf("%+v %v", all, err)
	}
}

func TestSupersedePlans(t *testing.T) {
	s, _ := openTemp(t)
	add := func(env, status string, auto bool) int64 {
		id, err := s.AddPlan(&api.Plan{Product: "shop", Environment: env, Status: status, By: "x", Auto: auto})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a1, a2, keep := add("prod", "ready", true), add("prod", "ready", true), add("prod", "ready", true)
	manual := add("prod", "ready", false)
	applied := add("prod", "applied", true)
	otherEnv := add("stage", "ready", true)
	if err := s.SupersedePlans("shop", "prod", keep); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{a1: "superseded", a2: "superseded", keep: "ready", manual: "ready", applied: "applied", otherEnv: "ready"} {
		if p, _ := s.Plan(id); p.Status != want {
			t.Errorf("plan %d is %s, want %s", id, p.Status, want)
		}
	}
	if err := s.SupersedePlans("shop", "prod", 0); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(keep); p.Status != "superseded" {
		t.Errorf("except 0 keeps nothing: %s", p.Status)
	}
}

func TestStartDeploymentWithHold(t *testing.T) {
	s, _ := openTemp(t)
	hold := &Hold{By: "alice", Reason: "manual apply"}
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, held, err := s.StartDeploymentWithHold(startDepl(id), hold); err != nil || !held {
		t.Fatalf("held %v, err %v", held, err)
	}
	if got, _ := s.EnvState("shop", "prod"); !got.Hold || got.HoldBy != "alice" || got.HoldReason != "manual apply" {
		t.Fatalf("%+v", got)
	}
	// A second start of another pair with nil hold leaves hold alone.
	id2 := addPlan(t, s, "shop", "stage", "ready", 0)
	if _, held, err := s.StartDeploymentWithHold(startDepl(id2), nil); err != nil || held {
		t.Fatalf("held %v, err %v", held, err)
	}
	if got, _ := s.EnvState("shop", "stage"); got.Hold {
		t.Fatalf("%+v", got)
	}
	// Busy: the hold is not set (a pair that is held already keeps its first holder).
	busy := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, _, err := s.StartDeploymentWithHold(startDepl(busy), &Hold{By: "bob", Reason: "x"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err=%v", err)
	}
	if got, _ := s.EnvState("shop", "prod"); got.HoldBy != "alice" {
		t.Fatalf("%+v", got)
	}
	// A pair on hold already: the start sets nothing and says so.
	if err := s.SetHold("shop", "dev", true, "carol", "first"); err != nil {
		t.Fatal(err)
	}
	id3 := addPlan(t, s, "shop", "dev", "ready", 0)
	if _, held, err := s.StartDeploymentWithHold(startDepl(id3), hold); err != nil || held {
		t.Fatalf("held %v, err %v", held, err)
	}
	if got, _ := s.EnvState("shop", "dev"); got.HoldBy != "carol" || got.HoldReason != "first" {
		t.Fatalf("%+v", got)
	}
}

func TestStartDeploymentRefusedSetsNoHold(t *testing.T) {
	s, _ := openTemp(t)
	hold := &Hold{By: "alice", Reason: "r"}
	// Busy on an environment without hold.
	run := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, err := s.StartDeployment(startDepl(run)); err != nil {
		t.Fatal(err)
	}
	busy := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, _, err := s.StartDeploymentWithHold(startDepl(busy), hold); !errors.Is(err, ErrBusy) {
		t.Fatalf("err=%v", err)
	}
	if got, _ := s.EnvState("shop", "prod"); got.Hold {
		t.Errorf("busy set hold: %+v", got)
	}
	// Not ready.
	cancelled := addPlan(t, s, "shop", "stage", "cancelled", 0)
	if _, _, err := s.StartDeploymentWithHold(startDepl(cancelled), hold); !errors.Is(err, ErrPlanStatus) {
		t.Fatalf("err=%v", err)
	}
	// Stale.
	st := &state.State{Format: 1, Product: "shop", Environment: "stage", Services: map[string]state.Service{"web": planService()}}
	if _, err := s.AddRevision(st, "manual", "x", 0); err != nil {
		t.Fatal(err)
	}
	stale := addPlan(t, s, "shop", "stage", "ready", 0)
	if _, _, err := s.StartDeploymentWithHold(startDepl(stale), hold); !errors.Is(err, ErrBaseChanged) {
		t.Fatalf("err=%v", err)
	}
	if got, _ := s.EnvState("shop", "stage"); got.Hold {
		t.Errorf("a refused start set hold: %+v", got)
	}
}

// TestStartAutomaticRefusesHeld: a start by automation is refused, in the
// transaction that would start it, when the pair is on hold; nothing
// changes. Without hold it starts like StartDeployment and sets no hold.
func TestStartAutomaticRefusesHeld(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.SetHold("shop", "prod", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, err := s.StartAutomatic(startDepl(id)); !errors.Is(err, ErrHeld) {
		t.Fatalf("err=%v", err)
	}
	if p, _ := s.Plan(id); p.Status != "ready" {
		t.Errorf("a refused start moved the plan: %s", p.Status)
	}
	if running, _ := s.RunningDeployments(); len(running) != 0 {
		t.Errorf("a refused start stored a deployment: %+v", running)
	}
	id2 := addPlan(t, s, "shop", "stage", "ready", 0)
	did, err := s.StartAutomatic(startDepl(id2))
	if err != nil || did == 0 {
		t.Fatalf("%d %v", did, err)
	}
	if p, _ := s.Plan(id2); p.Status != "applying" || p.DeploymentID != did {
		t.Errorf("%+v", p)
	}
	if got, _ := s.EnvState("shop", "stage"); got.Hold {
		t.Errorf("an automatic start set hold: %+v", got)
	}
}

func TestVerifyReleaseOnlyWithoutHold(t *testing.T) {
	s, _ := openTemp(t)
	if grew, err := s.VerifyRelease("shop", "prod", 3); err != nil || !grew {
		t.Fatalf("first: %v %v", grew, err)
	}
	if grew, err := s.VerifyRelease("shop", "prod", 3); err != nil || grew {
		t.Fatalf("same release: %v %v", grew, err)
	}
	if grew, err := s.VerifyRelease("shop", "prod", 2); err != nil || grew {
		t.Fatalf("lower release: %v %v", grew, err)
	}
	if err := s.SetHold("shop", "prod", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	if grew, err := s.VerifyRelease("shop", "prod", 5); err != nil || grew {
		t.Fatalf("on hold: %v %v", grew, err)
	}
	if got, _ := s.EnvState("shop", "prod"); got.VerifiedRelease != 3 {
		t.Fatalf("on hold the verified release changed: %+v", got)
	}
	if err := s.SetHold("shop", "prod", false, "alice", ""); err != nil {
		t.Fatal(err)
	}
	if grew, err := s.VerifyRelease("shop", "prod", 5); err != nil || !grew {
		t.Fatalf("after hold: %v %v", grew, err)
	}
}

// TestNewestAutoPlan: the newest plan of automation of the pair, whatever
// its status; nil when there is none.
func TestNewestAutoPlan(t *testing.T) {
	s, _ := openTemp(t)
	if p, err := s.NewestAutoPlan("shop", "prod"); err != nil || p != nil {
		t.Fatalf("%+v %v", p, err)
	}
	for _, p := range []api.Plan{
		{Product: "shop", Environment: "prod", Source: "release 1", Status: "applied", Auto: true, By: "automation"},
		{Product: "shop", Environment: "prod", Source: "release 2", Status: "failed", Auto: true, By: "automation"},
		{Product: "shop", Environment: "prod", Source: "manual", Status: "ready", By: "alice"},
		{Product: "shop", Environment: "stage", Source: "release 3", Status: "ready", Auto: true, By: "automation"},
	} {
		if _, err := s.AddPlan(&p); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := s.NewestAutoPlan("shop", "prod"); err != nil || p == nil || p.ID != 2 || p.Source != "release 2" {
		t.Errorf("%+v %v", p, err)
	}
}
