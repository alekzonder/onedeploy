package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// readyPlan makes plan 1 of crafter/testing: create dev on host-a.
func (e *cliEnv) readyPlan() {
	e.t.Helper()
	e.agent("host-a", map[string]string{"role": "web"})
	if code, _, errs := e.exec(devAt14, "plan", "crafter", "testing", "-f", "-"); code != 0 {
		e.t.Fatalf("plan: %d %s", code, errs)
	}
}

var clockRE = regexp.MustCompile(`(?m)^\d\d:\d\d:\d\d  `)

// withoutTimes replaces the time column of log lines by "T  ".
func withoutTimes(s string) string { return clockRE.ReplaceAllString(s, "T  ") }

func TestCLIApplyFollowsLog(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	e.run.logs["prepare host-a/dev"] = []string{"pulling \x1b[2J"}
	code, out, errs := e.exec("", "apply", "1", "--yes")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d err=%q\n%s", code, errs, out)
	}
	if !strings.HasPrefix(out, "plan 1  crafter/testing  (manual)  READY\n") {
		t.Errorf("the plan is not shown first:\n%s", out)
	}
	_, follow, _ := strings.Cut(out, "deployment 1 started\n")
	want := `the environment is now on hold (manual apply of plan 1): run "onedeploy resume crafter testing" to give it back to automation
T  host-a  dev  step 1 prepare dev on host-a: started
T  host-a  dev  pulling \x1b[2J
T  host-a  dev  step 1 prepare dev on host-a: done
T  host-a  dev  step 2 release dev on host-a: started
T  host-a  dev  step 2 release dev on host-a: done
T  deployment 1 applied
deployment 1 applied: crafter/testing is at revision 1
`
	if got := withoutTimes(follow); got != want {
		t.Errorf("follow:\n%s\nwant\n%s", got, want)
	}
	noControl(t, "apply", out)
}

func TestCLIApplyFailedRelease(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	e.run.results["release host-a/dev"] = api.TaskResult{OK: false, Error: "health check failed", Serves: "previous"}
	code, out, _ := e.exec("", "apply", "1", "--yes")
	if code != 1 {
		t.Errorf("code=%d", code)
	}
	want := "deployment 1 failed in release at step 2 (release dev on host-a): health check failed; serves: previous\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("summary:\n%s\nwant suffix %q", out, want)
	}
}

func TestCLIApplyNeedsYesWithoutTerminal(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	code, out, errs := e.exec("y\n", "apply", "1")
	if code != 2 || errs != "onedeploy: refusing to apply without --yes: the input is not a terminal\n" || strings.Contains(out, "started") {
		t.Errorf("code=%d err=%q", code, errs)
	}
	saved := isTerminal
	t.Cleanup(func() { isTerminal = saved })
	isTerminal = func(io.Reader) bool { return true }
	code, out, errs = e.exec("n\n", "apply", "1")
	if code != 1 || errs != "Apply plan 1 to crafter/testing? [y/N] onedeploy: not applied\n" || strings.Contains(out, "started") {
		t.Errorf("no: code=%d err=%q", code, errs)
	}
	if p, _ := e.st.Plan(1); p.Status != "ready" {
		t.Errorf("plan %s", p.Status)
	}
	code, out, _ = e.exec("YES\n", "apply", "1")
	if code != 0 || !strings.Contains(out, "deployment 1 applied") {
		t.Errorf("yes: code=%d\n%s", code, out)
	}
}

func TestCLIApplyNotReady(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	if code, _, _ := e.exec("", "plans", "cancel", "1"); code != 0 {
		t.Fatal("cancel")
	}
	saved := isTerminal
	t.Cleanup(func() { isTerminal = saved })
	isTerminal = func(io.Reader) bool { return true }
	code, out, errs := e.exec("y\n", "apply", "1")
	if code != 1 || errs != "onedeploy: plan 1 is cancelled: only a ready plan can be applied\n" || !strings.Contains(out, "CANCELLED") {
		t.Errorf("code=%d err=%q\n%s", code, errs, out)
	}
	if code, _, _ = e.exec("", "apply", "x"); code != 2 {
		t.Errorf("bad id: %d", code)
	}
	if code, _, _ = e.exec("", "apply"); code != 2 {
		t.Errorf("no id: %d", code)
	}
}

func TestCLIApplyDetach(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	e.run.hold = make(chan struct{})
	t.Cleanup(func() { close(e.run.hold) })
	code, out, _ := e.exec("", "apply", "1", "--yes", "--detach")
	_, tail, _ := strings.Cut(out, "apply with: onedeploy apply 1\n")
	if code != 0 || tail != "deployment 1 started\n"+
		"the environment is now on hold (manual apply of plan 1): run \"onedeploy resume crafter testing\" to give it back to automation\n"+
		"follow it with: onedeploy logs 1 -f\n" {
		t.Errorf("code=%d\n%q", code, tail)
	}
}

// signalWriter is a buffer that closes seen once it holds want.
type signalWriter struct {
	mu   sync.Mutex
	b    bytes.Buffer
	want string
	seen chan struct{}
	once sync.Once
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.b.Write(p)
	if strings.Contains(w.b.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

func (w *signalWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func TestCLIApplyInterrupted(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	e.run.hold = make(chan struct{})
	t.Cleanup(func() { close(e.run.hold) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &signalWriter{want: "step 1 prepare dev on host-a: started", seen: make(chan struct{})}
	var errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- executeContext(ctx, []string{"apply", "1", "--yes"}, strings.NewReader(""), out, &errb)
	}()
	select {
	case <-out.seen:
	case <-time.After(10 * time.Second):
		t.Fatalf("the log was not followed:\n%s", out.String())
	}
	cancel()
	if code := <-done; code != 1 || errb.String() != "onedeploy: the deployment continues; follow it with: onedeploy logs 1 -f\n" {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
	if d, _ := e.st.Deployment(1); d.Status != "running" {
		t.Errorf("the interrupt changed the deployment: %+v", d)
	}
}

func TestCLILogs(t *testing.T) {
	e := newCLIEnv(t)
	e.readyPlan()
	e.run.logs["release host-a/dev"] = []string{"started \x1b[2J\r"}
	if code, _, _ := e.exec("", "apply", "1", "--yes"); code != 0 {
		t.Fatal("apply")
	}
	code, out, _ := e.exec("", "logs", "1")
	if code != 0 || !strings.Contains(out, `host-a  dev  started \x1b[2J\r`+"\n") || !strings.HasSuffix(out, "deployment 1 applied\n") {
		t.Errorf("code=%d\n%s", code, out)
	}
	noControl(t, "logs", out)
	code, follow, _ := e.exec("", "logs", "1", "-f")
	if code != 0 || follow != out {
		t.Errorf("-f: code=%d\n%s", code, follow)
	}
	if code, _, errs := e.exec("", "logs", "9"); code != 1 || errs != "onedeploy: there is no deployment 9\n" {
		t.Errorf("unknown: %d %q", code, errs)
	}
	if code, _, _ := e.exec("", "logs", "0"); code != 2 {
		t.Errorf("bad id: %d", code)
	}
}

func TestCLIDeployments(t *testing.T) {
	e := newCLIEnv(t)
	if code, out, _ := e.exec("", "deployments"); code != 0 || out != "no deployments\n" {
		t.Errorf("empty: %d %q", code, out)
	}
	e.readyPlan()
	e.run.results["release host-a/dev"] = api.TaskResult{OK: false, Error: "boom \x1b[2J", Serves: "previous"}
	_, _, _ = e.exec("", "apply", "1", "--yes")
	code, out, _ := e.exec("", "deployments", "crafter", "testing")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 ||
		strings.Join(strings.Fields(lines[0]), " ") != "ID ENVIRONMENT PLAN STATUS STAGE REVISION BY STARTED FINISHED" ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), "1 crafter/testing 1 failed release 1 alice ") {
		t.Errorf("list: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "deployments", "--output", "json")
	var list []api.Deployment
	if err := json.Unmarshal([]byte(out), &list); code != 0 || err != nil || len(list) != 1 {
		t.Errorf("json: %d %v", code, err)
	}
	code, out, _ = e.exec("", "deployments", "show", "1")
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || !strings.HasPrefix(rows[0], "deployment 1  crafter/testing  plan 1  FAILED in release  revision 1") ||
		!strings.Contains(out, `  error: boom \x1b[2J`) {
		t.Errorf("show: %d\n%s", code, out)
	}
	var steps []string
	for _, r := range rows {
		steps = append(steps, strings.Join(strings.Fields(r), " "))
	}
	joined := strings.Join(steps, "\n")
	for _, want := range []string{"SEQ STAGE KIND AGENT SERVICE STATUS SERVES ERROR",
		"1 prepare prepare host-a dev done - -", `2 release release host-a dev failed previous boom \x1b[2J`} {
		if !strings.Contains(joined, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	noControl(t, "deployments show", out)
	if code, out, _ = e.exec("", "deployments", "show", "1", "-o", "json"); code != 0 || !strings.Contains(out, `"steps": [`) {
		t.Errorf("show json: %d\n%s", code, out)
	}
	if code, _, _ = e.exec("", "deployments", "Bad_name"); code != 2 {
		t.Errorf("bad name: %d", code)
	}
}

// TestCLIFollowRetriesALostConnection: a connection lost while following
// is retried from the same position; a master that stays away ends with
// the hint.
func TestCLIFollowRetriesALostConnection(t *testing.T) {
	savedPause, savedTries := followPause, followTries
	t.Cleanup(func() { followPause, followTries = savedPause, savedTries })
	followPause, followTries = time.Millisecond, 3
	var mu sync.Mutex
	calls := 0
	down := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n, off := calls, down
		mu.Unlock()
		if r.URL.Path == "/api/v1/deployments/1" {
			_ = json.NewEncoder(w).Encode(api.Deployment{ID: 1, Product: "crafter", Environment: "testing", Status: "applied", Revision: 3})
			return
		}
		if off || n == 1 || n == 3 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		if r.URL.Query().Get("after") == "0" {
			_ = json.NewEncoder(w).Encode(api.DeploymentLog{Lines: []api.DeploymentLogLine{{Seq: 1, Time: at, Text: "one"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(api.DeploymentLog{Lines: []api.DeploymentLogLine{{Seq: 2, Time: at, Text: "two"}}, Finished: true})
	}))
	t.Cleanup(ts.Close)
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "od_test")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := Execute([]string{"logs", "1", "-f"}, strings.NewReader(""), &out, &errb)
	if code != 0 || out.String() != "10:00:00  one\n10:00:00  two\n" {
		t.Errorf("code=%d err=%q out=%q", code, errb.String(), out.String())
	}
	mu.Lock()
	down = true
	mu.Unlock()
	out.Reset()
	errb.Reset()
	code = Execute([]string{"logs", "1", "-f"}, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.HasSuffix(errb.String(), "the deployment continues; follow it with: onedeploy logs 1 -f\n") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}

// TestCLILogRemoved: a log the master removed after log.max_age is said
// to be removed, with and without -f.
func TestCLILogRemoved(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.DeploymentLog{Lines: []api.DeploymentLogLine{}, Finished: true, Removed: true, MaxAge: "90d"})
	}))
	t.Cleanup(ts.Close)
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "od_test")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, args := range [][]string{{"logs", "7"}, {"logs", "7", "-f"}} {
		var out, errb bytes.Buffer
		code := Execute(args, strings.NewReader(""), &out, &errb)
		if code != 0 || out.String() != "the log of deployment 7 was removed after 90d\n" {
			t.Errorf("%q: code=%d err=%q out=%q", args, code, errb.String(), out.String())
		}
	}
}

func TestDeploymentAndLogNameTheUnit(t *testing.T) {
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	steps := []api.Step{
		{Seq: 1, Stage: "prepare", Agent: "web-1", Service: "dev-static", Slot: "8", Kind: "prepare", Status: "done"},
		{Seq: 2, Stage: "prepare", Agent: "web-1", Service: "dev", Kind: "prepare", Status: "done"},
		{Seq: 3, Stage: "release", Agent: "web-1", Service: "dev-static", Slot: "8", Kind: "release", Status: "failed", Error: "health check failed"},
	}
	d := api.Deployment{ID: 3, PlanID: 12, Product: "crafter", Environment: "testing", Status: "failed", Stage: "release",
		Started: at, By: "alice", Steps: steps}
	log := api.DeploymentLog{Finished: true, Lines: []api.DeploymentLogLine{
		{Seq: 1, Time: at, Agent: "web-1", Service: "dev-static", Slot: "8", Text: "pulling"},
	}}
	fakeMaster(t, map[string]any{
		"GET /api/v1/plans/12":          unitsPlan(),
		"POST /api/v1/plans/12/apply":   api.Deployment{ID: 3},
		"GET /api/v1/deployments/3":     d,
		"GET /api/v1/deployments/3/log": log,
	})
	e := &cliEnv{t: t}
	code, out, _ := e.exec("", "deployments", "show", "3")
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), "3 release release web-1 dev-static@8 failed - health check failed") {
		t.Errorf("show: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "logs", "3")
	if code != 0 || out != "10:00:00  web-1  dev-static@8  pulling\n" {
		t.Errorf("logs: %d %q", code, out)
	}
	code, out, _ = e.exec("", "apply", "12", "--yes")
	if code != 1 || !strings.HasSuffix(out, "deployment 3 failed in release at step 3 (release dev-static@8 on web-1): health check failed\n") {
		t.Errorf("apply: %d\n%s", code, out)
	}
}

func TestCLIRecovery(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	end, next := at.Add(time.Hour), at.Add(time.Minute)
	rec := &api.Recovery{
		Attempt: 2, PausedAt: &at, PauseBy: "alice", PauseReason: "migration",
		LastError: "agent offline", Deadline: &end, NextAttempt: &next,
		Units:   []api.UnitProgress{{Status: "failed", Agent: "a", Service: "dev", Slot: "2", Serving: 1, Wanted: 2}},
		History: []api.Attempt{{Number: 1, Error: "bad image", Steps: []api.Step{{TaskID: 111}}}},
	}
	var status, show bytes.Buffer
	if err := printEnvironmentStatus(&status, api.EnvironmentStatus{DeploymentID: 44, Recovery: rec, Hold: &api.Hold{By: "bob", Reason: "manual retry"}}); err != nil {
		t.Fatal(err)
	}
	a := app{stdout: &show}
	if err := a.printDeployment(&api.Deployment{ID: 44, RetryOf: 35, Recovery: rec, Status: "running", Steps: []api.Step{{TaskID: 222}}}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{status.String(), show.String()} {
		for _, want := range []string{"attempt 2", "agent offline", "paused", "migration", "next retry in 1m", "time left 1h", "failed", "dev@2", "1/2"} {
			if !strings.Contains(s, want) {
				t.Errorf("missing %q in %s", want, s)
			}
		}
	}
	if !strings.Contains(status.String(), "manual retry") {
		t.Error(status.String())
	}
	for _, want := range []string{"attempt 1", "bad image", "111", "222", "retry of 35"} {
		if !strings.Contains(show.String(), want) {
			t.Errorf("missing %q in %s", want, show.String())
		}
	}
}

func TestCLIRecoveryFollowAndResume(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/products/crafter/environments/testing/resume":
			_ = json.NewEncoder(w).Encode(api.ResumeResult{DeploymentID: 44, Resumed: true, Hold: true})
		case "/api/v1/deployments/44/log":
			var page api.DeploymentLog
			switch r.URL.Query().Get("after") {
			case "0":
				page.Lines = []api.DeploymentLogLine{{Seq: 1, Text: "attempt 1 failed"}, {Seq: 2, Text: "paused"}}
			case "2":
				page.Lines = []api.DeploymentLogLine{{Seq: 3, Text: "resumed"}, {Seq: 4, Text: "attempt 2 applied"}}
				page.Finished = true
			default:
				http.Error(w, "bad cursor", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(page)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "od_test")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errs bytes.Buffer
	if code := Execute([]string{"logs", "44", "-f"}, strings.NewReader(""), &out, &errs); code != 0 || withoutTimes(out.String()) != "T  attempt 1 failed\nT  paused\nT  resumed\nT  attempt 2 applied\n" {
		t.Fatalf("logs: %d %q %q", code, out.String(), errs.String())
	}
	out.Reset()
	if code := Execute([]string{"resume", "crafter", "testing", "--yes"}, strings.NewReader(""), &out, &errs); code != 0 || !strings.Contains(out.String(), "deployment 44 resumed\nautomation stays on hold") {
		t.Fatalf("resume: %d %q %q", code, out.String(), errs.String())
	}
}
