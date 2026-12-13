package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// applyDoc plans the state document and applies the plan; it returns the
// exit code of apply.
func (e *cliEnv) applyDoc(doc string, plan int) int {
	e.t.Helper()
	if code, _, errs := e.exec(doc, "plan", "crafter", "testing", "-f", "-"); code != 0 {
		e.t.Fatalf("plan: %d %s", code, errs)
	}
	code, _, _ := e.exec("", "apply", fmt.Sprint(plan), "--yes")
	return code
}

var devAt15 = strings.Replace(devAt14, `version: "14"`, `version: "15"`, 1)

func TestCLIRollback(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	if code, _, errs := e.exec("", "rollback", "crafter", "testing", "--yes"); code != 1 || errs != "onedeploy: nothing to roll back to\n" {
		t.Errorf("nothing yet: %d %q", code, errs)
	}
	if e.applyDoc(devAt14, 1) != 0 || e.applyDoc(devAt15, 2) != 0 {
		t.Fatal("apply")
	}

	code, out, errs := e.exec("", "rollback", "crafter", "testing", "--yes")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d err=%q\n%s", code, errs, out)
	}
	if !strings.HasPrefix(out, "plan 3  crafter/testing  (rollback to 1, from revision 2)  READY\n") ||
		!strings.Contains(out, "deployment 3 started\n") ||
		!strings.HasSuffix(out, "deployment 3 applied: crafter/testing is at revision 3\n") {
		t.Errorf("rollback:\n%s", out)
	}
	code, out, _ = e.exec("", "history", "crafter", "testing", "--limit", "1")
	if code != 0 || !strings.HasPrefix(out, "revision 3  ") || !strings.Contains(out, "  rollback to 1  by alice  deployment 3 applied\n") {
		t.Errorf("history:\n%s", out)
	}
	// A second rollback walks on below revision 1, not forward to 2.
	if code, _, errs := e.exec("", "rollback", "crafter", "testing", "--yes"); code != 1 || errs != "onedeploy: nothing to roll back to\n" {
		t.Errorf("second rollback: %d %q", code, errs)
	}

	// --to the revision the environment already has in content.
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devAt14, "dev")})
	e.run.status["host-a/dev"] = module.StatusResponse{Present: true, Converged: true}
	code, out, _ = e.exec("", "rollback", "crafter", "testing", "--to", "1", "--yes")
	if code != 0 || out != "nothing to change: crafter/testing is at revision 3\n" {
		t.Errorf("--to 1: %d %q", code, out)
	}
	code, out, _ = e.exec("", "rollback", "crafter", "testing", "--to", "2", "--yes", "--detach")
	if code != 0 || !strings.HasPrefix(out, "plan 4  crafter/testing  (rollback to 2, from revision 3)  READY\n") ||
		!strings.HasSuffix(out, "deployment 4 started\nfollow it with: onedeploy logs 4 -f\n") {
		t.Errorf("--to 2 --detach: %d\n%s", code, out)
	}
	if code, _, errs := e.exec("", "rollback", "crafter", "testing", "--to", "9", "--yes"); code != 1 || errs != "onedeploy: revision 9 of crafter/testing does not exist\n" {
		t.Errorf("--to 9: %d %q", code, errs)
	}
}

func TestCLIRollbackUsage(t *testing.T) {
	e := newCLIEnv(t)
	cases := [][]string{
		{"rollback", "crafter", "testing", "--to", "0", "--yes"},
		{"rollback", "crafter", "testing", "--to", "-3", "--yes"},
		{"rollback", "crafter", "testing", "--to", "x", "--yes"},
		{"rollback", "crafter", "--yes"},
		{"rollback", "Crab", "testing", "--yes"},
		{"retry", "crafter", "--yes"},
		{"retry", "crafter", "testing", "--deployment", "0", "--yes"},
		{"rollback", "crafter", "testing", "--replace", "-1", "--yes"},
		{"apply", "1", "--replace", "0", "--yes"},
		{"rollback", "crafter", "testing"},
		{"retry", "crafter", "testing"},
	}
	for _, args := range cases {
		if code, out, _ := e.exec("y\n", args...); code != 2 || out != "" {
			t.Errorf("%q: %d %q", args, code, out)
		}
	}
	if code, _, errs := e.exec("y\n", "retry", "crafter", "testing"); errs != "onedeploy: refusing to apply without --yes: the input is not a terminal\n" {
		t.Errorf("no terminal: %d %q", code, errs)
	}
	if plans, _ := e.st.Plans("", "", 0); len(plans) != 0 {
		t.Errorf("a plan was made: %+v", plans)
	}
}

func TestCLIRetry(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.run.results["release host-a/dev"] = api.TaskResult{OK: false, Error: "health check failed", Serves: "previous"}
	if e.applyDoc(devAt14, 1) != 1 {
		t.Fatal("the first apply did not fail")
	}
	delete(e.run.results, "release host-a/dev")

	code, out, errs := e.exec("", "retry", "crafter", "testing", "--yes")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d err=%q\n%s", code, errs, out)
	}
	if !strings.HasPrefix(out, "plan 2  crafter/testing  (manual, from revision 1)  READY\n") ||
		!strings.HasSuffix(out, "deployment 2 applied: crafter/testing is at revision 1\n") {
		t.Errorf("retry:\n%s", out)
	}
	code, _, errs = e.exec("", "retry", "crafter", "testing", "--yes")
	if code != 1 || errs != "onedeploy: nothing to retry: the last plan of crafter/testing did not fail\n" {
		t.Errorf("again: %d %q", code, errs)
	}
}

func TestCLIAudit(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	if code, _, _ := e.exec(devAt14, "plan", "crafter", "testing", "-f", "-"); code != 0 {
		t.Fatal("plan")
	}
	if code, _, _ := e.exec("", "plans", "cancel", "1"); code != 0 {
		t.Fatal("cancel")
	}
	if code, _, _ := e.exec("", "plans", "cancel", "1"); code != 1 {
		t.Fatal("cancel again")
	}
	if err := e.st.Audit(api.AuditEntry{Token: "web\x1b[2J", TokenKind: "agent", Action: "agent.hello", Detail: "evil\r\x1b[2J", OK: true}); err != nil {
		t.Fatal(err)
	}

	code, out, errs := e.exec("", "audit")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	noControl(t, "audit", out)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "TIME") {
		t.Fatalf("audit:\n%s", out)
	}
	for i, want := range []string{
		`web\x1b[2J (agent)  agent.hello  -                ok       evil\r\x1b[2J`,
		"alice (user)        plan.cancel  crafter/testing  refused  plan 1 is cancelled: only a ready plan can be cancelled",
		"alice (user)        plan.cancel  crafter/testing  ok       plan 1 cancelled",
		"alice (user)        plan.create  crafter/testing  ok       plan 1 ready",
	} {
		if _, rest, _ := strings.Cut(lines[i+1], "  "); strings.TrimSpace(rest) != want {
			t.Errorf("line %d: %q, want %q", i+1, strings.TrimSpace(rest), want)
		}
	}

	code, out, _ = e.exec("", "audit", "crafter", "testing", "--limit", "1", "-o", "json")
	var entries []api.AuditEntry
	if err := json.Unmarshal([]byte(out), &entries); code != 0 || err != nil || len(entries) != 1 || entries[0].Action != "plan.cancel" || entries[0].OK {
		t.Errorf("json: %d %v\n%s", code, err, out)
	}
	if code, out, _ := e.exec("", "audit", "flat683"); code != 0 || out != "no audit entries\n" {
		t.Errorf("empty: %d %q", code, out)
	}
	for _, args := range [][]string{{"audit", "--limit", "0"}, {"audit", "-o", "yaml"}, {"audit", "Crab"}, {"audit", "a", "b", "c"}} {
		if code, _, _ := e.exec("", args...); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}

func TestRetryDeployment(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.run.results["release host-a/dev"] = api.TaskResult{Error: "failed"}
	if e.applyDoc(devAt14, 1) != 1 {
		t.Fatal("wanted failure")
	}
	delete(e.run.results, "release host-a/dev")
	if code, _, errs := e.exec(devAt15, "plan", "crafter", "testing", "-f", "-"); code != 0 {
		t.Fatal(errs)
	}
	if code, out, errs := e.exec("", "retry", "crafter", "testing", "--deployment", "1", "--yes"); code != 0 || !strings.Contains(out, "retry of deployment 1") {
		t.Fatalf("%d %s %s", code, errs, out)
	}
}

func TestApplyConfirmsReplacementAndShowsChangedPlan(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/v1/plans/1":
			_ = json.NewEncoder(w).Encode(api.Plan{ID: 1, Status: "ready", Replaces: 44})
		case "POST /api/v1/plans/1/apply?replace=44":
			attempts.Add(1)
			w.Header().Set("Location", "/api/v1/plans/2")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(api.Error{Error: "changed"})
		case "GET /api/v1/plans/2":
			_ = json.NewEncoder(w).Encode(api.Plan{ID: 2, Status: "ready", Replaces: 44})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ONEDEPLOY_SERVER", srv.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "od_test")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	e := &cliEnv{t: t}
	if code, out, _ := e.exec("", "apply", "1", "--yes"); code == 0 || attempts.Load() != 0 || !strings.Contains(out, "replaces deployment 44") {
		t.Fatalf("%d: %s", code, out)
	}
	if code, out, errs := e.exec("", "apply", "1", "--yes", "--replace", "44"); code != 1 || attempts.Load() != 1 || !strings.Contains(out, "onedeploy apply 2") {
		t.Fatalf("%d: %s %s", code, out, errs)
	}
}
