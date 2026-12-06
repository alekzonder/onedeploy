package server

import (
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/pkg/module"
)

const detailPath = "/api/v1/products/crafter/environments/testing"

func (e *env) detail() api.EnvironmentStatus {
	e.t.Helper()
	code, body := e.do("GET", detailPath, e.user, nil)
	var st api.EnvironmentStatus
	decode(e.t, body, &st)
	if code != 200 {
		e.t.Fatalf("detail: %d %s", code, body)
	}
	return st
}

// reason is the sync and the reason of dev on web1.
func (e *env) devReason() (string, string) {
	e.t.Helper()
	st := e.detail()
	if len(st.Agents) != 1 || st.Agents[0].Name != "web1" || len(st.Agents[0].Services) != 1 {
		e.t.Fatalf("agents %+v", st.Agents)
	}
	return st.Sync, st.Agents[0].Services[0].Reason
}

func TestStatusSync(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("GET", "/api/v1/status", e.user, nil)
	var all []api.EnvironmentStatus
	decode(t, body, &all)
	if code != 200 || len(all) != 3 || all[0].Environment != "production" || all[1].Environment != "testing" ||
		all[2].Product != "flat683" || all[1].Sync != "empty" || all[1].Deploy != "auto" || all[1].Agents != nil {
		t.Fatalf("status: %d %s", code, body)
	}
	code, body = e.do("GET", "/api/v1/status?product=flat683", e.user, nil)
	all = nil
	decode(t, body, &all)
	if code != 200 || len(all) != 1 || all[0].Product != "flat683" {
		t.Errorf("status of flat683: %d %s", code, body)
	}
	if code, _ = e.do("GET", "/api/v1/status?product=nope", e.user, nil); code != 404 {
		t.Errorf("status of nope: %d", code)
	}

	e.register("web1", crafterTesting)
	e.revision(devState("12"))
	ok := module.StatusResponse{Present: true, Converged: true, Serving: 1, Wanted: 1}
	cases := []struct {
		name     string
		report   *api.ServiceStatus
		sync     string
		reason   string
		advance  time.Duration
		applying bool
	}{
		{"not released", nil, "out of sync", "not released", 0, false},
		{"other version", &api.ServiceStatus{Released: released(t, "14"), Status: ok}, "out of sync", "released 14, desired 12", 0, false},
		{"not converged", &api.ServiceStatus{Released: released(t, "12"), Status: module.StatusResponse{Present: true, Serving: 1, Wanted: 2}}, "out of sync", "not converged: 1 of 2 serving", 0, false},
		{"status unknown", &api.ServiceStatus{Released: released(t, "12"), StatusError: "docker is not running"}, "out of sync", "status unknown: docker is not running", 0, false},
		{"synced", &api.ServiceStatus{Released: released(t, "12"), Status: ok}, "synced", "", 0, false},
		{"applying", &api.ServiceStatus{Released: released(t, "12"), Status: ok}, "applying", "", 0, true},
		{"offline", &api.ServiceStatus{Released: released(t, "12"), Status: ok}, "out of sync", "agent offline, last report 2026-12-03T10:00:00Z", time.Minute, false},
	}
	for _, c := range cases {
		if c.report != nil {
			c.report.Service, c.report.Module = "dev", "docker"
			e.reports("web1", *c.report)
		} else {
			e.reports("web1")
		}
		if c.applying {
			d := &api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing", Status: "running", Stage: "release", Started: e.clock.Now(), By: "alice"}
			if _, err := e.st.AddDeployment(d); err != nil {
				t.Fatal(err)
			}
		}
		e.clock.Advance(c.advance)
		sync, reason := e.devReason()
		if sync != c.sync || reason != c.reason {
			t.Errorf("%s: sync %q reason %q, want %q %q", c.name, sync, reason, c.sync, c.reason)
		}
		if c.applying {
			d, _ := e.st.RunningDeployments()
			d[0].Status = "applied"
			if err := e.st.UpdateDeployment(&d[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStatusSyncTwoAgentsAndANewRevision(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.register("web2", crafterTesting)
	e.revision(devState("12"))
	ok := module.StatusResponse{Present: true, Converged: true, Serving: 1, Wanted: 1}
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok})
	e.reports("web2", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "11"), Status: ok})
	st := e.detail()
	if st.Sync != "out of sync" || len(st.Agents) != 2 || st.Agents[0].Services[0].Reason != "" ||
		!st.Agents[0].Services[0].InSync || st.Agents[1].Services[0].Reason != "released 11, desired 12" {
		t.Errorf("one agent behind: %+v", st)
	}
	e.reports("web2", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok})
	if st = e.detail(); st.Sync != "synced" {
		t.Errorf("both at 12: %+v", st)
	}
	e.revision(devState("13")) // the reports are of the old revision
	st = e.detail()
	if st.Sync != "out of sync" || st.Revision != 2 || st.Agents[0].Services[0].Reason != "released 12, desired 13" ||
		st.Agents[1].Services[0].Reason != "released 12, desired 13" {
		t.Errorf("new revision: %+v", st)
	}
}

func TestReleasedOtherWithoutAField(t *testing.T) {
	svc := mustState(t, devState("12")).Services["dev"]
	if got := releasedOther("dev", svc, svc); got != "released 12, desired 12, other fields" {
		t.Errorf("%q", got)
	}
}

func TestStatusExtraServiceIsOutOfSync(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.revision(devState("12"))
	ok := module.StatusResponse{Present: true, Converged: true}
	e.reports("web1",
		api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok},
		api.ServiceStatus{Service: "old", Module: "docker", Released: released(t, "3"), Status: ok})
	st := e.detail()
	if st.Sync != "out of sync" || len(st.Agents[0].Services) != 2 || st.Agents[0].Services[1].Service != "old" ||
		st.Agents[0].Services[1].Reason != "not in the desired state" || st.AgentsOnline != 1 || st.AgentsTotal != 1 {
		t.Errorf("%+v", st)
	}
}

func TestStatusUnplacedService(t *testing.T) {
	e := newEnv(t)
	e.revision(devState("12"))
	st := e.detail()
	if st.Sync != "out of sync" || len(st.Unplaced) != 1 || st.Unplaced[0] != "dev" || st.Revision != 1 || st.Source != "manual" {
		t.Errorf("%+v", st)
	}
}

func TestStatusLeftServices(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.register("web2", api.Pair{Product: "crafter", Environment: "production"})
	e.revision(devState("12"))
	ok := module.StatusResponse{Present: true, Converged: true}
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok})
	e.reports("web2", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "11"), Status: ok})
	st := e.detail()
	if st.Sync != "synced" || len(st.Left) != 1 || st.Left[0].Agent != "web2" || st.Left[0].Service != "dev" ||
		st.Left[0].Actual == nil || st.Left[0].Actual.Version != "11" || st.Left[0].Reason != "the agent no longer serves crafter/testing" {
		t.Errorf("%+v", st)
	}
	if err := e.st.SetAgentDisabled("web1", true); err != nil {
		t.Fatal(err)
	}
	st = e.detail()
	if st.Sync != "out of sync" || len(st.Agents) != 0 || len(st.Left) != 2 || st.Left[0].Agent != "web1" ||
		st.Left[0].Reason != "the agent is disabled" || st.AgentsTotal != 0 {
		t.Errorf("%+v", st)
	}
}

// where is placement: an agent that released the desired service under
// another where, on a host that still matches, is in sync.
func TestStatusWhereOnlyChangeIsSynced(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.revision(strings.Replace(devState("12"), "where: { role: web }", "where: { role: web, tier: front }", 1))
	ok := module.StatusResponse{Present: true, Converged: true, Serving: 1, Wanted: 1}
	if err := e.st.UpsertAgent(api.Hello{Name: "web1", Version: "1", Serves: []api.Pair{crafterTesting},
		Labels: map[string]string{"role": "web", "tier": "front"}}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok})
	if sync, reason := e.devReason(); sync != "synced" || reason != "" {
		t.Errorf("sync %q reason %q", sync, reason)
	}
}

// staticState is crafter/testing with static at 8, keep_versions 2 and
// kept 7, 6.
func staticState() string {
	return `format: 1
product: crafter
environment: testing
services:
  static:
    module: docker
    artifact: { ref: registry.example/crafter/static, version: "8" }
    keep_versions: 2
    kept: [{version: "7"}, {version: "6"}]
    where: { role: web }
`
}

// slotReport is what an agent reports of static at the slot of the
// version, converged.
func slotReport(t *testing.T, slot string) api.ServiceStatus {
	t.Helper()
	svc := mustState(t, staticState()).Services["static"]
	svc.KeepVersions, svc.Kept = 0, nil
	svc.Artifact.Version = slot
	return api.ServiceStatus{Service: "static", Slot: slot, Module: "docker", Released: &svc,
		Status: module.StatusResponse{Present: true, Converged: true, Serving: 1, Wanted: 1}}
}

// rowsOf is the rows of the first agent, one "service@slot desired: reason"
// each ("-" for no desired artifact).
func rowsOf(st api.EnvironmentStatus) string {
	var rows []string
	for _, r := range st.Agents[0].Services {
		desired := "-"
		if r.Desired != nil {
			desired = r.Desired.Version
		}
		rows = append(rows, r.Service+"@"+r.Slot+" "+desired+": "+r.Reason)
	}
	return strings.Join(rows, "; ")
}

func TestStatusOfSlots(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.revision(staticState())
	e.reports("web1", slotReport(t, "8"), slotReport(t, "7"))
	st := e.detail()
	if got := rowsOf(st); st.Sync != "out of sync" || got != "static@8 8: ; static@7 7: ; static@6 6: not released" {
		t.Errorf("6 missing: %s %s", st.Sync, got)
	}

	e.reports("web1", slotReport(t, "8"), slotReport(t, "7"), slotReport(t, "6"))
	if st = e.detail(); st.Sync != "synced" {
		t.Errorf("all three: %+v", st)
	}

	e.reports("web1", slotReport(t, "8"), slotReport(t, "7"), slotReport(t, "6"), slotReport(t, "5"))
	st = e.detail()
	if got := rowsOf(st); st.Sync != "out of sync" ||
		got != "static@8 8: ; static@7 7: ; static@6 6: ; static@5 -: not in the desired state" {
		t.Errorf("surplus 5: %s %s", st.Sync, got)
	}

	plain := slotReport(t, "5")
	plain.Slot = ""
	e.reports("web1", slotReport(t, "8"), slotReport(t, "7"), slotReport(t, "6"), plain)
	st = e.detail()
	if got := rowsOf(st); st.Sync != "out of sync" ||
		got != "static@8 8: ; static@7 7: ; static@6 6: ; static@ -: not in the desired state" {
		t.Errorf("plain static: %s %s", st.Sync, got)
	}

	e.register("web2", api.Pair{Product: "crafter", Environment: "production"})
	e.reports("web2", slotReport(t, "7"))
	st = e.detail()
	if len(st.Left) != 1 || st.Left[0].Agent != "web2" || st.Left[0].Service != "static" || st.Left[0].Slot != "7" {
		t.Errorf("left: %+v", st.Left)
	}
}

// A service with a slot on an agent where the desired revision has it
// plain is not in the desired state.
func TestStatusOfASlotOfAPlainService(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	e.revision(devState("12"))
	ok := module.StatusResponse{Present: true, Converged: true, Serving: 1, Wanted: 1}
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12"), Status: ok},
		api.ServiceStatus{Service: "dev", Slot: "11", Module: "docker", Released: released(t, "11"), Status: ok})
	st := e.detail()
	rows := st.Agents[0].Services
	if st.Sync != "out of sync" || len(rows) != 2 || !rows[0].InSync || rows[0].Slot != "" || rows[1].Slot != "11" ||
		rows[1].Reason != "not in the desired state" {
		t.Errorf("%+v", st)
	}
}

// A slot on an agent of the environment the service is not placed on.
func TestStatusOfASlotNotPlacedHere(t *testing.T) {
	e := newEnv(t)
	e.register("web1", crafterTesting)
	db := helloOf("db1", crafterTesting)
	db.Labels = map[string]string{"role": "db"}
	if err := e.st.UpsertAgent(db, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.revision(staticState())
	e.reports("db1", slotReport(t, "7"))
	st := e.detail()
	if len(st.Agents) != 2 || st.Agents[0].Name != "db1" || len(st.Agents[0].Services) != 1 ||
		st.Agents[0].Services[0].Slot != "7" || st.Agents[0].Services[0].Reason != "not placed on this agent" {
		t.Errorf("%+v", st.Agents)
	}
}
