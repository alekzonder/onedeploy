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
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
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
// without hold name, and triggers a pair only when a version differs; a
// provider that fails triggers nothing and is logged once per distinct
// failure, and once when it answers again.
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

	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); len(triggers) != 0 {
		t.Fatalf("unchanged: %q", triggers)
	}
	if got := meta.questions(); !slices.Equal(got, []string{path}) {
		t.Errorf("asked %q", got)
	}
	meta.set(path, 4, nil)
	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); !slices.Equal(triggers, []string{"crafter/testing"}) {
		t.Fatalf("changed: %q", triggers)
	}
	if err := e.st.SetHold("crafter", "testing", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); len(triggers) != 1 {
		t.Fatalf("on hold: %q", triggers)
	}
	if err := e.st.SetHold("crafter", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	e.desire("testing", state.Secrets{"db_password": 4})
	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); len(triggers) != 1 {
		t.Fatalf("at the latest version: %q", triggers)
	}

	meta.set(path, 5, errors.New("Get \"https://openbao:8200/v1/kv/metadata/x\": connection refused"))
	for range 3 {
		e.s.secretsTick(ctx)
	}
	meta.set(path, 5, errors.New("openbao answered 503"))
	e.s.secretsTick(ctx)
	meta.set(path, 4, nil)
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); len(triggers) != 1 {
		t.Fatalf("the provider failed: %q", triggers)
	}
	log := e.logText()
	if n := strings.Count(log, `msg="secrets check: the secrets provider did not answer"`); n != 2 ||
		!strings.Contains(log, "connection refused") || !strings.Contains(log, "openbao answered 503") {
		t.Errorf("%d warnings:\n%s", n, log)
	}
	if n := strings.Count(log, `msg="secrets check: the secrets provider answers again"`); n != 1 {
		t.Errorf("%d recoveries:\n%s", n, log)
	}
	if got := rec.titles(); len(got) != 0 {
		t.Errorf("the tick notified %q", got)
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
// found. When the secret is back, that is logged once.
func TestSecretsTickGoesOnPastAMissingSecret(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets.Provider, cfg.Secrets.Interval, cfg.Secrets.Path = "openbao", time.Minute, secrets.DefaultPath
	meta := &fakeMeta{latest: map[string]int{}}
	e := newEnvWithOptions(t, cfg, WithSecrets(meta))
	auto := e.withAutomation()
	const rotated = "onedeploy/crafter/testing/dev/db_password"
	e.desire("production", state.Secrets{"api_key": 2}) // production sorts before testing; api_key is not there
	e.desire("testing", state.Secrets{"db_password": 3})
	meta.set(rotated, 4, nil)
	ctx := context.Background()
	e.s.secretsTick(ctx)
	e.s.secretsTick(ctx)
	if _, triggers := auto.calls(); !slices.Equal(triggers, []string{"crafter/testing", "crafter/testing"}) {
		t.Fatalf("triggers %q", triggers)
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
	if _, triggers := auto.calls(); slices.Contains(triggers, "crafter/production") {
		t.Errorf("the missing secret triggered: %q", triggers)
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
