package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// fakeMeta is a secrets provider that answers the latest versions it is
// given, or fails with err.
type fakeMeta struct {
	mu     sync.Mutex
	latest map[string]int
	err    error
	asked  []string
}

func (f *fakeMeta) Latest(_ context.Context, path string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, path)
	if f.err != nil {
		return 0, f.err
	}
	v, ok := f.latest[path]
	if !ok {
		return 0, fmt.Errorf("%s: %w", path, secrets.ErrNotFound)
	}
	return v, nil
}

func (f *fakeMeta) Usable(context.Context, string, int) (bool, error) { return true, nil }

func (f *fakeMeta) set(path string, v int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latest[path], f.err = v, err
}

func (f *fakeMeta) questions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// desire stores a revision of crafter/<env> with dev naming the secrets.
func (e *env) desire(environment string, sec state.Secrets) {
	e.t.Helper()
	st := &state.State{Format: state.Format, Product: "crafter", Environment: environment, Services: map[string]state.Service{
		"dev": {Module: "docker", Artifact: state.Artifact{Ref: "registry.example/crafter/dev", Version: "14"}, Secrets: sec,
			Params: params.Map{}},
	}}
	if _, err := e.st.AddRevision(st, "release 1", "alice", 0); err != nil {
		e.t.Fatal(err)
	}
}

// TestSecretsTickTriggersOnlyOnChange: the tick asks the provider for the
// latest version of every secret the desired revisions of the pairs
// without hold name, and asks automation for a recheck of a pair only when
// what it sees differs from what the last complete check saw: the first
// look is a baseline, and a newer version that stays unapplied is one
// recheck, not one per tick. A provider that fails triggers nothing and is
// logged once per distinct failure, and once when it answers again.
func TestSecretsTickTriggersOnlyOnChange(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	rec := e.recordNotifications()
	const path = "onedeploy/crafter/testing/dev/db_password"
	meta.set(path, 3, nil)
	e.desire("testing", state.Secrets{"db_password": 3})
	e.desire("production", nil)
	ctx := context.Background()

	// The first look compares with the desired revision.
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 0 {
		t.Fatalf("the first look: %q", got)
	}
	if got := meta.questions(); !slices.Equal(got, []string{path}) {
		t.Errorf("asked %q", got)
	}
	meta.set(path, 4, nil)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing"}) {
		t.Fatalf("changed: %q", got)
	}
	// Version 4 stays unapplied (a plan waits for a person): no more.
	for range 5 {
		e.s.secretsTick(ctx)
	}
	if got := auto.rechecked(); len(got) != 1 {
		t.Fatalf("unchanged since the last look: %q", got)
	}
	if err := e.st.SetHold("crafter", "testing", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	meta.set(path, 5, nil)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 1 {
		t.Fatalf("on hold: %q", got)
	}
	e.desire("testing", state.Secrets{"db_password": 5})
	if err := e.st.SetHold("crafter", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	// Back from hold the first look compares with the desired revision
	// again, which has version 5.
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 1 {
		t.Fatalf("the first look after hold: %q", got)
	}

	meta.set(path, 6, errors.New("Get \"https://openbao:8200/v1/kv/metadata/x\": connection refused"))
	for range 3 {
		e.s.secretsTick(ctx)
	}
	meta.set(path, 6, errors.New("openbao answered 503"))
	e.s.secretsTick(ctx)
	meta.set(path, 5, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 1 {
		t.Fatalf("the provider failed: %q", got)
	}
	if _, triggers := auto.calls(); len(triggers) != 0 {
		t.Errorf("plain triggers: %q", triggers)
	}
	log := e.logText()
	if n := strings.Count(log, `msg="secrets check: the secrets provider did not answer"`); n != 2 ||
		!strings.Contains(log, "connection refused") || !strings.Contains(log, "openbao answered 503") {
		t.Errorf("%d warnings:\n%s", n, log)
	}
	if n := strings.Count(log, `msg="secrets check: the secrets provider answers again"`); n != 1 {
		t.Errorf("%d recoveries:\n%s", n, log)
	}
	if n := strings.Count(log, `msg="secrets check: automation looks at the environment again" product=crafter environment=testing reason="a secret changed in the secrets provider"`); n != 1 {
		t.Errorf("%d lines of a change:\n%s", n, log)
	}
	if got := rec.titles(); len(got) != 0 {
		t.Errorf("the tick notified %q", got)
	}
}

// TestSecretsTickRechecksFailedPlansWhenTheProviderIsBack: when the
// provider answers again after it failed, every pair without hold whose
// last plan of automation failed its checks is rechecked, once.
func TestSecretsTickRechecksFailedPlansWhenTheProviderIsBack(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	const path = "onedeploy/crafter/testing/dev/db_password"
	meta.set(path, 3, nil)
	e.desire("testing", state.Secrets{"db_password": 3})
	e.desire("production", state.Secrets{"db_password": 3})
	meta.set("onedeploy/crafter/production/dev/db_password", 3, nil)
	ctx := context.Background()
	e.s.secretsTick(ctx)
	for _, env := range []string{"testing", "production"} {
		if err := e.st.SetAutoAttempt("crafter", env, store.AutoAttempt{TargetHash: "x", TargetRelease: 2,
			Outcome: reconciler.OutcomePlanFailed, Notified: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.SetHold("crafter", "production", true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	meta.set(path, 3, errors.New("connection refused"))
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 0 {
		t.Fatalf("while the provider fails: %q", got)
	}
	meta.set(path, 3, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing"}) {
		t.Errorf("the provider is back: %q", got)
	}
}

// TestSecretsTickLooksAtTheFailedPlan: a secret the newest plan of
// automation names, and the desired revision does not, is looked at; its
// appearance is a change (the plan failed because it was missing), its
// absence at the first look is none.
func TestSecretsTickLooksAtTheFailedPlan(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	meta.set("onedeploy/crafter/testing/dev/db_password", 3, nil)
	e.desire("testing", state.Secrets{"db_password": 3})
	ctx := context.Background()
	e.s.secretsTick(ctx)
	target := &state.State{Format: state.Format, Product: "crafter", Environment: "testing", Services: map[string]state.Service{
		"dev": {Module: "docker", Artifact: state.Artifact{Ref: "registry.example/crafter/dev", Version: "15"},
			Secrets: state.Secrets{"db_password": 3, "api_key": 0}, Params: params.Map{}},
	}}
	if _, err := e.st.AddPlan(&api.Plan{Product: "crafter", Environment: "testing", Source: "release 2", Status: "failed",
		Target: target, Auto: true, By: "automation"}); err != nil {
		t.Fatal(err)
	}
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 0 {
		t.Fatalf("api_key is missing, as when the plan failed: %q", got)
	}
	if got := meta.questions(); !slices.Contains(got, "onedeploy/crafter/testing/dev/api_key") {
		t.Errorf("api_key was not looked at: %q", got)
	}
	if strings.Contains(e.logText(), "api_key of service dev no longer exists") {
		t.Errorf("a secret of a plan was warned about as one of the desired revision:\n%s", e.logText())
	}
	meta.set("onedeploy/crafter/testing/dev/api_key", 1, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing"}) {
		t.Errorf("api_key appeared: %q", got)
	}
}

// TestSecretsTickWithoutProvider: without a provider there is nothing to
// look at.
func TestSecretsTickWithoutProvider(t *testing.T) {
	e := newEnv(t)
	auto := e.withAutomation()
	e.desire("testing", state.Secrets{"db_password": 3})
	e.s.secretsTick(context.Background())
	if _, triggers := auto.calls(); len(triggers) != 0 {
		t.Errorf("%q", triggers)
	}
}

// TestLogRetentionOfTheMaster: the retention job deletes the logs of the
// deployments that finished more than log.max_age ago and logs the
// counts; the log route then answers that the log was removed, which it
// does not say of a log that is only empty.
func TestLogRetentionOfTheMaster(t *testing.T) {
	cfg := testConfig()
	cfg.Log.MaxAge = 24 * time.Hour
	e := newEnvWith(t, cfg)
	now := e.clock.Now()
	addFinished := func(at time.Time, lines int) int64 {
		t.Helper()
		d := &api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing", Status: "running", Stage: "release",
			Started: at.Add(-time.Minute), By: "alice"}
		id, err := e.st.AddDeployment(d)
		if err != nil {
			t.Fatal(err)
		}
		for i := range lines {
			if err := e.st.AppendLog(id, "web1", "dev", []api.LogLine{{Time: at, Text: fmt.Sprintf("line %d", i)}}); err != nil {
				t.Fatal(err)
			}
		}
		d.Status, d.Finished = "applied", &at
		if err := e.st.FinishDeployment(d, "applied"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := addFinished(now.Add(-48*time.Hour), 3)
	empty := addFinished(now.Add(-time.Hour), 0)
	e.s.retain()
	if !strings.Contains(e.logText(), `msg="old logs and tasks removed" max_age=1d log_lines=3 tasks=0`) {
		t.Errorf("log:\n%s", e.logText())
	}
	code, raw := e.do(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/log", old), e.user, nil)
	if code != 200 || string(raw) != `{"lines":[],"finished":true,"removed":true,"max_age":"1d"}`+"\n" {
		t.Errorf("removed: %d %s", code, raw)
	}
	code, raw = e.do(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/log", empty), e.user, nil)
	if code != 200 || string(raw) != `{"lines":[],"finished":true}`+"\n" {
		t.Errorf("empty: %d %s", code, raw)
	}
	before := e.logText()
	e.s.retain()
	if strings.Count(e.logText(), "old logs and tasks removed") != strings.Count(before, "old logs and tasks removed") {
		t.Errorf("nothing removed is not logged:\n%s", e.logText())
	}
	// max_age 0 keeps everything.
	e.cfg.Log.MaxAge = 0
	code, raw = e.do(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/log", old), e.user, nil)
	if code != 200 || strings.Contains(string(raw), "removed") {
		t.Errorf("max_age 0: %d %s", code, raw)
	}
}

// TestSecretsTickGoesOnPastAMissingSecret: a secret that no longer exists
// for one pair is logged once for that pair and triggers nothing; the
// check goes on, so a rotated secret of a pair sorted after it is still
// found. When the secret is back, that is logged once, and it is a change.
func TestSecretsTickGoesOnPastAMissingSecret(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	const rotated = "onedeploy/crafter/testing/dev/db_password"
	e.desire("production", state.Secrets{"api_key": 2}) // production sorts before testing; api_key is not there
	e.desire("testing", state.Secrets{"db_password": 3})
	meta.set(rotated, 3, nil)
	ctx := context.Background()
	e.s.secretsTick(ctx)
	meta.set(rotated, 4, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing"}) {
		t.Fatalf("rechecks %q", got)
	}
	log := e.logText()
	gone := `msg="secrets check: crafter/production: secret api_key of service dev no longer exists in the secrets provider"`
	if strings.Count(log, gone) != 1 || strings.Contains(log, "did not answer") {
		t.Errorf("log:\n%s", log)
	}
	meta.set("onedeploy/crafter/production/dev/api_key", 2, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if n := strings.Count(e.logText(), `msg="secrets check: crafter/production: secret api_key of service dev exists again"`); n != 1 {
		t.Errorf("%d recoveries:\n%s", n, e.logText())
	}
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing", "crafter/production"}) {
		t.Errorf("the secret that exists again: %q", got)
	}
}

// TestMissingSecretForgottenWhenNoLongerNamed: a missing secret the
// desired revision no longer names is forgotten silently; named again and
// still missing, it is a new warning.
func TestMissingSecretForgottenWhenNoLongerNamed(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	e.withAutomation()
	meta.set("onedeploy/crafter/testing/dev/other", 1, nil)
	ctx := context.Background()
	gone := `msg="secrets check: crafter/testing: secret api_key of service dev no longer exists in the secrets provider"`
	e.desire("testing", state.Secrets{"api_key": 2})
	e.s.secretsTick(ctx)
	e.desire("testing", state.Secrets{"other": 1})
	e.s.secretsTick(ctx)
	if log := e.logText(); strings.Count(log, gone) != 1 || strings.Contains(log, "exists again") {
		t.Fatalf("log:\n%s", log)
	}
	e.desire("testing", state.Secrets{"api_key": 2})
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if log := e.logText(); strings.Count(log, gone) != 2 || strings.Contains(log, "exists again") {
		t.Errorf("log:\n%s", log)
	}
}

// TestRotationWhileAPlanWaitsIsPlannedOnce: on approve, a rotation while
// the plan of the release waits makes one recheck and one new plan (its
// check and status tasks); the next five ticks build nothing.
func TestRotationWhileAPlanWaitsIsPlannedOnce(t *testing.T) {
	cfg := testConfig()
	cfg.Products["crafter"].Environments["testing"] = config.Environment{Deploy: config.DeployApprove}
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Hour, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	const path = "onedeploy/crafter/testing/dev/db_password"
	meta.set(path, 1, nil)
	e := newEnvWithOptions(t, cfg, WithSecrets(meta), WithAutomation())
	runner := e.withRunner()
	e.withDeployRunner()
	e.hello()
	_, stopped, cancel := e.start()
	doc := strings.Replace(string(devRelease("14")), "      artifact: { ref: registry.example/crafter/dev }\n", "      artifact: { ref: registry.example/crafter/dev }\n      secrets: [db_password]\n", 1)
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.publisher, []byte(doc)); code != 201 {
		t.Fatalf("push: %d %s", code, body)
	}
	readyPlans := func() []api.Plan {
		plans, err := e.st.Plans("crafter", "testing", 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []api.Plan
		for _, p := range plans {
			if p.Status == "ready" {
				out = append(out, p)
			}
		}
		return out
	}
	waitFor(t, "the plan of release 1", func() bool { return len(readyPlans()) == 1 })
	if code, body := e.apply(readyPlans()[0].ID); code != 202 && code != 200 && code != 201 {
		t.Fatalf("apply: %d %s", code, body)
	}
	waitFor(t, "release 1 applied", func() bool {
		d, err := e.st.Desired("crafter", "testing")
		return err == nil && d != nil && e.envState().AutoOutcome == "applied"
	})
	ctx := context.Background()
	e.s.secretsTick(ctx) // the baseline
	meta.set(path, 2, nil)
	e.s.secretsTick(ctx)
	waitFor(t, "the plan of the rotation", func() bool {
		r := readyPlans()
		return len(r) == 1 && r[0].Target.Services["dev"].Secrets["db_password"] == 2
	})
	waits := func() int {
		return strings.Count(e.logText(), `msg="automation: the plan of the target waits for a person: nothing is done" product=crafter environment=testing`)
	}
	allPlans := func() int {
		plans, err := e.st.Plans("crafter", "testing", 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(plans)
	}
	tasks, passes, plans := runner.count(), waits(), allPlans()
	for range 5 {
		e.s.secretsTick(ctx)
	}
	// One pass more, of its own: when it logged, every pass a tick could
	// have caused ran before it (passes of a pair run one at a time).
	e.s.trigger(api.Pair{Product: "crafter", Environment: "testing"})
	waitFor(t, "the pass of the trigger", func() bool { return waits() > passes })
	if n := runner.count() - tasks; n != 2 {
		t.Errorf("%d tasks after the rotation was planned, want the 2 of the one pass triggered", n)
	}
	if n := strings.Count(e.logText(), `msg="secrets check: automation looks at the environment again"`); n != 1 {
		t.Errorf("%d rechecks:\n%s", n, e.logText())
	}
	if n := allPlans(); n != plans || len(readyPlans()) != 1 {
		t.Errorf("%d plans, %d before the ticks; %d ready", n, plans, len(readyPlans()))
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

// TestSecretsTickRechecksAPlanBuiltDuringAnUnseenOutage: the newest plan
// of automation failed its secrets check while the provider did not
// answer, between two checks; every secret it names exists now, so the
// pair is rechecked, once per target.
func TestSecretsTickRechecksAPlanBuiltDuringAnUnseenOutage(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	meta.set("onedeploy/crafter/testing/dev/db_password", 3, nil)
	e.desire("testing", state.Secrets{"db_password": 3})
	ctx := context.Background()
	e.s.secretsTick(ctx)
	failed := func(version string) {
		t.Helper()
		target := &state.State{Format: state.Format, Product: "crafter", Environment: "testing", Services: map[string]state.Service{
			"dev": {Module: "docker", Artifact: state.Artifact{Ref: "registry.example/crafter/dev", Version: version},
				Secrets: state.Secrets{"db_password": 3}, Params: params.Map{}},
		}}
		if _, err := e.st.AddPlan(&api.Plan{Product: "crafter", Environment: "testing", Source: "release 2", Status: "failed",
			Target: target, Auto: true, By: "automation", Checks: []api.Check{{Name: "secrets", Details: []string{
				"service dev: secret db_password cannot read: connection refused"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	failed("15")
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); !slices.Equal(got, []string{"crafter/testing"}) {
		t.Fatalf("after the failed plan: %q", got)
	}
	// The recheck failed again for the same target: no more.
	failed("15")
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 1 {
		t.Fatalf("the same target failed again: %q", got)
	}
	// Another target is rechecked once again.
	failed("16")
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if got := auto.rechecked(); len(got) != 2 {
		t.Errorf("a new target: %q", got)
	}
}
