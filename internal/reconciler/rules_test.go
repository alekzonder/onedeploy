package reconciler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
)

// vault is a secrets provider: the latest version of every path it has,
// secrets.ErrNotFound for another, or err for every question.
type vault struct {
	mu     sync.Mutex
	latest map[string]int
	err    error
}

func newVault() *vault { return &vault{latest: map[string]int{}} }

func (v *vault) Latest(_ context.Context, path string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return 0, v.err
	}
	n, ok := v.latest[path]
	if !ok {
		return 0, fmt.Errorf("%s: %w", path, secrets.ErrNotFound)
	}
	return n, nil
}

func (v *vault) Usable(_ context.Context, path string, version int) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return false, v.err
	}
	return version <= v.latest[path], nil
}

func (v *vault) set(secret string, version int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.latest["onedeploy/shop/testing/web/"+secret] = version
}

func (v *vault) down(down bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.err = nil
	if down {
		v.err = errors.New("connection refused")
	}
}

var _ secrets.Meta = (*vault)(nil)

// secretDoc is a release of web at the version, whose web names the
// secrets in testing and production.
func secretDoc(version string, names ...string) string {
	return strings.Replace(fmt.Sprintf(releaseDoc, "", version), "      artifact: { ref: img/web }\n",
		"      artifact: { ref: img/web }\n      secrets: ["+strings.Join(names, ", ")+"]\n", 1)
}

// productionOnlyDoc is a release of web at the version whose production
// has params that testing does not have.
func productionOnlyDoc(version, params string) string {
	return strings.Replace(fmt.Sprintf(releaseDoc, "", version), "        production: {}\n",
		"        production: { params: { "+params+" } }\n", 1)
}

// TestReleaseThatChangesNothingHereIsVerified: release 2 changes only
// production; testing has nothing to change and verifies it with no plan,
// no event and no deployment, and production gets its plan. The
// remembered attempt of testing names release 2.
func TestReleaseThatChangesNothingHereIsVerified(t *testing.T) {
	w := newWorld(t, nil)
	w.releaseDoc(productionOnlyDoc("1", ""))
	w.settle()
	plans := w.plans("production")
	if len(plans) != 1 {
		t.Fatalf("production: %q", w.plansText("production"))
	}
	if d := w.apply(plans[0].ID, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	testingPlans, starts, events := len(w.plans("testing")), w.cd.count(), len(w.eventKinds())
	n := w.releaseDoc(productionOnlyDoc("1", "replicas: 2"))
	w.settle()
	if len(w.plans("testing")) != testingPlans || w.cd.count() != starts {
		t.Errorf("testing got plans %q, starts %d", w.plansText("testing"), w.cd.count())
	}
	es := w.envState("testing")
	if es.VerifiedRelease != n || es.AutoTargetRelease != n || es.AutoOutcome != OutcomeApplied || es.AutoTargetHash != w.desired("testing").ContentHash {
		t.Errorf("testing after release %d: %+v", n, es)
	}
	if d := w.desired("testing"); d.Source != "release 1" {
		t.Errorf("the desired revision of testing changed: %s", d.Source)
	}
	same(t, "events after the release", w.eventKinds()[events:], []string{"plan-ready production"})
	got := w.plans("production")
	if len(got) != 2 || got[0].Source != fmt.Sprintf("release %d", n) || got[0].Status != planner.StatusReady {
		t.Errorf("production: %q", w.plansText("production"))
	}
	if n := w.logs.count(`msg="automation: release verified"`, "environment=testing", "release=2"); n != 1 {
		t.Errorf("the verification of release 2 was logged %d times", n)
	}
	// More passes change nothing more.
	w.trigger("testing")
	if len(w.eventKinds()) != events+1 || len(w.plans("production")) != 2 {
		t.Errorf("%q %q", w.eventKinds(), w.plansText("production"))
	}
}

// TestOutageAtTargetDoesNothing: the secrets provider does not answer while
// testing is at its target: passes (a trigger, a restart) store no plan,
// send no event and leave the outcome as it is. A new release during the
// outage fails once; the outage over, a recheck brings it.
func TestOutageAtTargetDoesNothing(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	v := newVault()
	v.set("db_password", 3)
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.releaseDoc(secretDoc("1", "db_password"))
	w.settle()
	before := w.envState("testing")
	if before.AutoOutcome != OutcomeApplied || before.VerifiedRelease != 1 {
		t.Fatalf("%+v", before)
	}
	v.down(true)
	w.trigger("testing")
	w.restart()
	w.trigger("testing")
	same(t, "plans during the outage", w.plansText("testing"), []string{"1 release 1 applied auto=true by=automation"})
	same(t, "events during the outage", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing"})
	if es := w.envState("testing"); es != before {
		t.Errorf("the outcome changed: %+v, was %+v", es, before)
	}

	w.releaseDoc(secretDoc("2", "db_password"))
	w.settle()
	w.trigger("testing")
	same(t, "plans after release 2", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 2 failed auto=true by=automation"})
	same(t, "events after release 2", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing", "plan-failed testing"})
	v.down(false)
	w.r.Recheck("shop", "testing")
	w.settle()
	if w.desiredVersion("testing") != "2" || w.envState("testing").AutoOutcome != OutcomeApplied {
		t.Errorf("after the outage: %q %+v", w.plansText("testing"), w.envState("testing"))
	}
	same(t, "events after the outage", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing", "plan-failed testing",
		"plan-ready testing", "apply-succeeded testing"})
}

// TestRecheckRebuildsAFailedPlan: a plan that failed its checks is not
// rebuilt by a trigger, but by a recheck, without a second notification;
// a secret that appears makes it pass. A target that failed to deploy is
// not tried again by a recheck.
func TestRecheckRebuildsAFailedPlan(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	v := newVault()
	v.set("db_password", 1)
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.releaseDoc(secretDoc("1", "db_password", "api_key"))
	w.settle()
	w.trigger("testing")
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 failed auto=true by=automation"})
	w.r.Recheck("shop", "testing")
	w.settle()
	same(t, "plans after a recheck", w.plansText("testing"), []string{
		"1 release 1 failed auto=true by=automation", "2 release 1 failed auto=true by=automation"})
	same(t, "events", w.eventKinds(), []string{"plan-failed testing"})
	v.set("api_key", 1)
	w.r.Recheck("shop", "testing")
	w.settle()
	if w.desiredVersion("testing") != "1" {
		t.Fatalf("the plan was not applied: %q", w.plansText("testing"))
	}
	same(t, "events after the secret appeared", w.eventKinds(), []string{"plan-failed testing", "plan-ready testing", "apply-succeeded testing"})
	// A recheck of an unknown pair is ignored.
	w.r.Recheck("shop", "staging")

	w.hosts.setFail("2")
	w.releaseDoc(secretDoc("2", "db_password", "api_key"))
	w.settle()
	starts := w.cd.count()
	for range 3 {
		w.r.Recheck("shop", "testing")
		w.settle()
	}
	if w.cd.count() != starts || w.envState("testing").AutoOutcome != OutcomeDeployFailed {
		t.Errorf("a recheck tried the failed target again: starts %d, was %d; %+v", w.cd.count(), starts, w.envState("testing"))
	}
}

// TestFailedPlanSupersedesOlderReadyPlan: on approve, the ready plan of
// release 1 is superseded when the plan of release 2 fails its checks;
// it cannot be applied, and the failure is told once.
func TestFailedPlanSupersedesOlderReadyPlan(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployApprove}})
	v := newVault()
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.release("1")
	w.settle()
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 ready auto=true by=automation"})
	w.releaseDoc(secretDoc("2", "db_password")) // db_password does not exist
	w.settle()
	same(t, "plans after release 2", w.plansText("testing"), []string{
		"1 release 1 superseded auto=true by=automation", "2 release 2 failed auto=true by=automation"})
	if _, err := w.dp.Start(1, "alice"); err == nil || !strings.Contains(err.Error(), "plan 1 is superseded: only a ready plan can be applied") {
		t.Errorf("apply the superseded plan: %v", err)
	}
	w.trigger("testing")
	same(t, "events", w.eventKinds(), []string{"plan-ready testing", "plan-failed testing"})
}

// panicking is a planner whose Prepare panics.
type panicking struct{ Planner }

func (panicking) Prepare(context.Context, string, string, planner.Source, string) (*api.Plan, error) {
	panic("the planner broke")
}

// TestPanicInAPassIsRecovered: a pass that panics is logged with the pair
// and the stack; the reconciler goes on, and the next trigger of the pair
// is reconciled.
func TestPanicInAPassIsRecovered(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	w.r.pl = panicking{w.pl}
	w.trigger("testing")
	if n := w.logs.count(`msg="automation: the pass panicked; the environment waits for its next trigger"`, "environment=testing",
		`panic="the planner broke"`, "stack=", "goroutine"); n != 1 {
		t.Errorf("the panic was logged %d times:\n%s", n, w.logs.b.String())
	}
	if w.retryCount() != 0 {
		t.Errorf("a panic asked for a retry")
	}
	w.r.pl = w.pl
	w.release("2")
	w.settle()
	if v := w.hosts.version("t", "web"); v != "2" {
		t.Errorf("after the panic: web on t is %q", v)
	}
}

// preview asks for the preview of testing and checks its action and text.
func (w *world) preview(env, action, text string) *api.Plan {
	w.t.Helper()
	p, what, err := w.r.Preview(context.Background(), "shop", env)
	if err != nil || what == nil || what.Action != action || what.Text != text {
		w.t.Fatalf("preview of %s: %+v %v; want %s %q", env, what, err, action, text)
	}
	return p
}

func (w *world) hold(env string) {
	w.t.Helper()
	if err := w.st.SetHold("shop", env, true, "alice", ""); err != nil {
		w.t.Fatal(err)
	}
}

// TestPreviewSaysWhatAutomationWillDo: resume's preview is what a pass
// would do, for every case a pass tells apart.
func TestPreviewSaysWhatAutomationWillDo(t *testing.T) {
	t.Run("apply", func(t *testing.T) {
		w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
		w.hold("testing")
		w.release("1")
		w.settle()
		if p := w.preview("testing", PreviewApply, "automation will apply this plan of release 1 (deploy: auto)"); p == nil || p.Source != "release 1" {
			t.Errorf("%+v", p)
		}
	})
	t.Run("approve and waits", func(t *testing.T) {
		w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployApprove}})
		w.hold("testing")
		w.release("1")
		w.settle()
		if p := w.preview("testing", PreviewApprove, "automation will leave this plan of release 1 ready for a person (deploy: approve)"); p == nil {
			t.Error("no plan")
		}
		if err := w.st.SetHold("shop", "testing", false, "", ""); err != nil {
			t.Fatal(err)
		}
		w.trigger("testing")
		w.hold("testing")
		if p := w.preview("testing", PreviewWaits, "plan 1 of release 1 already waits for a person: onedeploy apply 1"); p == nil {
			t.Error("no plan")
		}
		if len(w.plans("testing")) != 1 {
			t.Errorf("the preview stored a plan: %q", w.plansText("testing"))
		}
	})
	t.Run("nothing and at target", func(t *testing.T) {
		w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
		w.release("1")
		w.settle()
		w.hold("testing")
		if p := w.preview("testing", PreviewNothing, "automation would change nothing"); p != nil {
			t.Errorf("%+v", p)
		}
		w.hosts.drift("t", "web")
		if p := w.preview("testing", PreviewAtTarget, "the environment is at automation's target (release 1); automation acts on a new "+
			"release or pin only: to repair the hosts, onedeploy plan shop testing"); p != nil {
			t.Errorf("%+v", p)
		}
	})
	t.Run("failed before", func(t *testing.T) {
		w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
		w.release("1")
		w.settle()
		w.hosts.setFail("2")
		w.release("2")
		w.settle()
		p, err := w.pl.Build(context.Background(), "shop", "testing", planner.Source{Kind: planner.SourceRelease, Release: 1}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		w.apply(p.ID, "alice") // a rollback by hand: hold
		if !w.envState("testing").Hold {
			t.Fatal("not on hold")
		}
		if p := w.preview("testing", PreviewFailedBefore, "release 2 failed to deploy here; automation will not apply it again: "+
			"onedeploy retry shop testing, or wait for a new release"); p != nil {
			t.Errorf("a plan is shown: %+v", p)
		}
	})
	t.Run("plan fails", func(t *testing.T) {
		w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
		w.pl.WithSecrets(newVault(), secrets.DefaultPath)
		w.hold("testing")
		w.releaseDoc(secretDoc("1", "db_password"))
		w.settle()
		p := w.preview("testing", PreviewPlanFailed, "the plan of release 1 fails its checks (secrets): automation applies nothing")
		if p == nil || p.Status != planner.StatusFailed {
			t.Errorf("%+v", p)
		}
	})
	t.Run("waiting", func(t *testing.T) {
		w := newWorld(t, nil)
		w.hold("production")
		w.preview("production", PreviewWaiting, "automation waits: no release has been verified on testing yet")
		w.hold("testing")
		w.preview("testing", PreviewWaiting, "automation waits: no release of shop has been accepted yet")
	})
}

// countMoves counts the plans the reconciler moves from one status to
// another (supersede) from now on.
func (w *world) countMoves() *atomic.Int32 {
	var moves atomic.Int32
	w.r.movePlan = func(id int64, from, to string, d int64) error {
		moves.Add(1)
		return w.st.MovePlan(id, from, to, d)
	}
	return &moves
}

// secretVersion is the version of web's secret in the desired revision.
func (w *world) secretVersion(env, secret string) int {
	d := w.desired(env)
	if d == nil {
		return 0
	}
	return d.State.Services["web"].Secrets[secret]
}

// TestOutageKeepsTheWaitingPlanOfARotation: on approve, the plan of a
// rotated secret waits; while the secrets provider cannot be read, passes
// build a target that only looks like the desired revision: they change
// nothing (the plan stays ready, the stored state is the same, no event)
// and the preview says that automation waits for the provider. Once it
// answers, the plan is still there and can be applied.
func TestOutageKeepsTheWaitingPlanOfARotation(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployApprove}})
	v := newVault()
	v.set("db_password", 1)
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.releaseDoc(secretDoc("1", "db_password"))
	w.settle()
	if d := w.apply(w.plans("testing")[0].ID, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	w.settle()
	v.set("db_password", 2)
	w.trigger("testing")
	same(t, "plans after the rotation", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 1 ready auto=true by=automation"})
	before, events := w.envState("testing"), w.eventKinds()
	moves := w.countMoves()

	v.down(true)
	for range 3 {
		w.trigger("testing")
	}
	same(t, "plans during the outage", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 1 ready auto=true by=automation"})
	if es := w.envState("testing"); es != before {
		t.Errorf("the stored state changed: %+v, was %+v", es, before)
	}
	same(t, "events during the outage", w.eventKinds(), events)
	if n := moves.Load(); n != 0 {
		t.Errorf("%d plans were moved during the outage", n)
	}
	if n := w.logs.count(`msg="automation: the secrets provider cannot be read: nothing is done"`, "environment=testing"); n != 3 {
		t.Errorf("the debug line was logged %d times, want 3", n)
	}
	w.preview("testing", PreviewWaiting, "automation waits: the secrets provider cannot be read")

	v.down(false)
	w.trigger("testing")
	same(t, "plans after the outage", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 1 ready auto=true by=automation"})
	if d := w.apply(2, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	w.settle()
	if n := w.secretVersion("testing", "db_password"); n != 2 {
		t.Errorf("the rotation was not applied: version %d", n)
	}
}

// TestOutageKeepsDeployFailed: the rotation failed to deploy in prepare,
// so the desired revision is still the old one; while the secrets
// provider cannot be read, passes leave the remembered outcome
// deploy-failed as it is.
func TestOutageKeepsDeployFailed(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	v := newVault()
	v.set("db_password", 1)
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.releaseDoc(secretDoc("1", "db_password"))
	w.settle()
	w.hosts.mu.Lock()
	w.hosts.failPrepare = "1"
	w.hosts.mu.Unlock()
	v.set("db_password", 2)
	w.trigger("testing")
	before, events := w.envState("testing"), w.eventKinds()
	if before.AutoOutcome != OutcomeDeployFailed {
		t.Fatalf("%+v %q", before, w.plansText("testing"))
	}
	moves := w.countMoves()
	v.down(true)
	for range 3 {
		w.trigger("testing")
	}
	if es := w.envState("testing"); es != before {
		t.Errorf("the stored state changed: %+v, was %+v", es, before)
	}
	same(t, "events during the outage", w.eventKinds(), events)
	if n := moves.Load(); n != 0 {
		t.Errorf("%d plans were moved during the outage", n)
	}
}

// TestFailedReplanKeepsTheWaitingPlanOfItsTarget: on approve, the plan of
// release 2 waits; during an outage a pass builds the plan of the same
// target again and it fails: the waiting plan is kept (only plans of
// another target are superseded), the failure is told as before. When the
// provider answers again, the waiting plan is the plan of the target: no
// second plan, no second plan-ready, and it can be applied.
func TestFailedReplanKeepsTheWaitingPlanOfItsTarget(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployApprove}})
	v := newVault()
	v.set("db_password", 1)
	w.pl.WithSecrets(v, secrets.DefaultPath)
	w.releaseDoc(secretDoc("1", "db_password"))
	w.settle()
	if d := w.apply(1, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	w.settle()
	w.releaseDoc(secretDoc("2", "db_password"))
	w.settle()
	same(t, "plans", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 2 ready auto=true by=automation"})

	v.down(true)
	w.trigger("testing")
	w.trigger("testing")
	same(t, "plans during the outage", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 2 ready auto=true by=automation",
		"3 release 2 failed auto=true by=automation"})
	same(t, "events during the outage", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing",
		"plan-ready testing", "plan-failed testing"})

	v.down(false)
	w.r.Recheck("shop", "testing")
	w.settle()
	w.trigger("testing")
	same(t, "plans after the outage", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 2 ready auto=true by=automation",
		"3 release 2 failed auto=true by=automation"})
	same(t, "events after the outage", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing",
		"plan-ready testing", "plan-failed testing"})
	if es := w.envState("testing"); es.AutoOutcome != OutcomeWaiting {
		t.Errorf("the outcome after the outage: %+v", es)
	}
	if d := w.apply(2, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	w.settle()
	if v := w.desiredVersion("testing"); v != "2" {
		t.Errorf("testing runs %q", v)
	}
}
