package notify

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

var update = flag.Bool("update", false, "rewrite the golden files of TestTexts")

// fake puts the fake onenotify first in PATH and returns the directory
// it records its calls in.
func fake(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", testmods.FakeOnenotify()+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_ONENOTIFY_DIR", dir)
	return dir
}

func calls(t *testing.T, dir string) []testmods.OnenotifyCall {
	t.Helper()
	got, err := testmods.OnenotifyCalls(dir)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func testLog() (*slog.Logger, *logBuffer) {
	b := &logBuffer{}
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})), b
}

// TestSendArguments: the command line is built without a shell, every
// value in the --flag=value form (a title or a tag that starts with "-"
// is not read as a flag), and the text goes on standard input.
func TestSendArguments(t *testing.T) {
	dir := fake(t)
	log, _ := testLog()
	s := &Sender{Command: "onenotify", Config: "/etc/onenotify/config.yaml", Channels: []string{"ops", "phone"},
		Tags: []string{"deploy", "-x"}, Log: log}
	s.Send(context.Background(), Message{Kind: reconciler.EventPlanReady, Title: "-PLAN crafter/testing $(id)", Level: LevelInfo,
		Text: "dev: 12 -> 14\n'quoted' `cmd`\n"})
	got := calls(t, dir)
	if len(got) != 1 {
		t.Fatalf("calls %+v", got)
	}
	want := []string{"--config=/etc/onenotify/config.yaml", "send", "--title=-PLAN crafter/testing $(id)", "--level=info",
		"--text-file=-", "--tag=deploy", "--tag=-x", "--channel=ops", "--channel=phone"}
	if !slices.Equal(got[0].Args, want) {
		t.Errorf("args\n got %q\nwant %q", got[0].Args, want)
	}
	if got[0].Stdin != "dev: 12 -> 14\n'quoted' `cmd`\n" {
		t.Errorf("stdin %q", got[0].Stdin)
	}
	// Without a config, channels and tags: only what send needs.
	s = &Sender{Command: "onenotify", Log: log}
	s.Send(context.Background(), Message{Kind: KindAgentOnline, Title: "AGENT ONLINE web1", Level: LevelOK, Text: "x"})
	got = calls(t, dir)
	if want := []string{"send", "--title=AGENT ONLINE web1", "--level=ok", "--text-file=-"}; len(got) != 2 || !slices.Equal(got[1].Args, want) {
		t.Errorf("args %+v", got)
	}
}

// TestSendFiltersByOn: only the kinds of on are sent; no on is every kind.
func TestSendFiltersByOn(t *testing.T) {
	dir := fake(t)
	log, _ := testLog()
	s := &Sender{Command: "onenotify", On: map[string]bool{reconciler.EventApplyFailed: true}, Log: log}
	s.Send(context.Background(), Message{Kind: reconciler.EventPlanReady, Title: "PLAN a/b", Level: LevelInfo})
	if got := calls(t, dir); len(got) != 0 {
		t.Fatalf("plan-ready was sent: %+v", got)
	}
	if s.Wants(reconciler.EventPlanReady) || !s.Wants(reconciler.EventApplyFailed) {
		t.Errorf("wants")
	}
	s.Send(context.Background(), Message{Kind: reconciler.EventApplyFailed, Title: "APPLY FAILED a/b", Level: LevelError})
	if got := calls(t, dir); len(got) != 1 || got[0].Args[1] != "--title=APPLY FAILED a/b" {
		t.Fatalf("apply-failed: %+v", got)
	}
	all := &Sender{Command: "onenotify", Log: log}
	for _, k := range Kinds {
		if !all.Wants(k) {
			t.Errorf("no on: %s is not wanted", k)
		}
	}
}

// TestKindsAreTheConfigs: the kinds the configuration accepts in on are
// those notify sends.
func TestKindsAreTheConfigs(t *testing.T) {
	want := []string{"release-failed", "plan-ready", "plan-failed", "apply-succeeded", "apply-failed", "apply-recovering", "apply-superseded", "agent-offline", "agent-online"}
	if !slices.Equal(Kinds, want) || !slices.Equal(Kinds, config.NotifyKinds) {
		t.Errorf("notify %q, config %q, want %q", Kinds, config.NotifyKinds, want)
	}
}

// TestSendFailureIsNotFatal: a command that fails, does not finish in
// time or is not there is a warning in the log with the kind and what the
// command said, and Send returns.
func TestSendFailureIsNotFatal(t *testing.T) {
	dir := fake(t)
	log, buf := testLog()
	s := &Sender{Command: "onenotify", Log: log}
	m := Message{Kind: reconciler.EventApplyFailed, Title: "APPLY FAILED crafter/testing", Level: LevelError, Text: "x"}

	write(t, filepath.Join(dir, "exit"), "2")
	write(t, filepath.Join(dir, "stderr"), "onenotify: there is no channel \"nope\"\x1b[31m\n"+strings.Repeat("y", 2000))
	s.Send(context.Background(), m)
	text := buf.String()
	for _, want := range []string{"level=WARN", `msg="notification not sent: onenotify failed"`, "kind=apply-failed",
		`title="APPLY FAILED crafter/testing"`, "exit code 2", `there is no channel \"nope\"\\x1b[31m`} {
		if !strings.Contains(text, want) {
			t.Errorf("the log lacks %s:\n%s", want, text)
		}
	}
	if DefaultTimeout != 15*time.Second { // longer than onenotify's own wait for its spool
		t.Errorf("the default timeout is %s", DefaultTimeout)
	}
	if strings.Contains(text, strings.Repeat("y", 600)) || strings.Contains(text, "\x1b") {
		t.Errorf("stderr is not cut or not escaped:\n%.300s", text)
	}

	// Exit code 1: queued by onenotify, delivered with its next run.
	write(t, filepath.Join(dir, "exit"), "1")
	s.Send(context.Background(), m)
	if strings.Count(buf.String(), "level=WARN") != 1 ||
		!strings.Contains(buf.String(), `level=INFO msg="notification queued by onenotify: a channel did not deliver it yet" kind=apply-failed title="APPLY FAILED crafter/testing"`) {
		t.Errorf("exit 1 is info, not a warning:\n%s", buf.String())
	}

	// Too slow: killed after the timeout.
	_ = os.Remove(filepath.Join(dir, "exit"))
	write(t, filepath.Join(dir, "sleep"), "5")
	s.Timeout = 200 * time.Millisecond
	start := time.Now()
	s.Send(context.Background(), m)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("a slow onenotify held Send for %s", took)
	}
	if !strings.Contains(buf.String(), `msg="notification not sent: onenotify did not finish in time"`) {
		t.Errorf("timeout:\n%s", buf.String())
	}

	// Not there.
	s = &Sender{Command: "onenotify-not-installed", Log: log}
	s.Send(context.Background(), m)
	if !strings.Contains(buf.String(), `msg="notification not sent: cannot start onenotify-not-installed"`) {
		t.Errorf("not found:\n%s", buf.String())
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestQueueNeverBlocks: posting never waits for onenotify; a full queue
// drops the message with a warning that counts the drops; Close drains
// what is queued for a bounded time only.
func TestQueueNeverBlocks(t *testing.T) {
	dir := fake(t)
	write(t, filepath.Join(dir, "sleep"), "1")
	log, buf := testLog()
	q := NewQueue(&Sender{Command: "onenotify", Log: log}, 2)
	start := time.Now()
	for i := range 10 {
		q.Post(Message{Kind: reconciler.EventPlanReady, Title: fmt.Sprintf("PLAN a/b %d", i), Level: LevelInfo})
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("posting took %s", took)
	}
	// Two wait in the queue, one may be taken by the sender already.
	if !strings.Contains(buf.String(), `msg="notification dropped: too many are waiting"`) ||
		!strings.Contains(buf.String(), "dropped=7") && !strings.Contains(buf.String(), "dropped=8") {
		t.Errorf("drops:\n%s", buf.String())
	}
	start = time.Now()
	q.Close(300 * time.Millisecond)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("close took %s", took)
	}
	if !strings.Contains(buf.String(), `msg="notifications not sent: the master stops"`) {
		t.Errorf("close:\n%s", buf.String())
	}
	q.Post(Message{Kind: reconciler.EventPlanReady, Title: "after close", Level: LevelInfo}) // ignored, no panic
	q.Close(time.Second)                                                                     // again: no panic

	// A queue that is not full delivers everything, in order.
	_ = os.Remove(filepath.Join(dir, "sleep"))
	dir = fake(t)
	q = NewQueue(&Sender{Command: "onenotify", Log: log}, 16)
	for i := range 3 {
		q.Post(Message{Kind: reconciler.EventPlanReady, Title: fmt.Sprintf("PLAN a/b %d", i), Level: LevelInfo})
	}
	q.Close(10 * time.Second)
	got := calls(t, dir)
	if len(got) != 3 || got[2].Args[1] != "--title=PLAN a/b 2" {
		t.Errorf("%+v", got)
	}
}

// The world of the golden texts.
var (
	t1      = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	revOld  = "4c1a0b2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c"
	revNew  = "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"
	release = &Release{Number: 118, Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Subject: "fix login redirect"}
)

func svc(version, rev string, secrets state.Secrets) *state.Service {
	return &state.Service{Module: "docker", Artifact: state.Artifact{Ref: "registry.example/crafter/x", Version: version, Revision: rev},
		Secrets: secrets}
}

func testPlan(env string) *api.Plan {
	return &api.Plan{ID: 57, Product: "crafter", Environment: env, Source: "release 118", Status: "ready", Auto: true, By: "automation",
		Actions: []api.Action{
			{Agent: "host-a", Service: "api", Action: state.Create, To: svc("14", revNew, nil)},
			{Agent: "host-a", Service: "dev", Action: state.Update, Fields: []string{"secrets", "version"},
				From: svc("12", revOld, state.Secrets{"db_password": 3}), To: svc("14", revNew, state.Secrets{"db_password": 4, "api_key": 1})},
			{Agent: "host-b", Service: "dev", Action: state.Update, Fields: []string{"secrets", "version"},
				From: svc("12", revOld, state.Secrets{"db_password": 3}), To: svc("14", revNew, state.Secrets{"db_password": 4, "api_key": 1})},
			{Agent: "host-a", Service: "old", Action: state.Remove, From: svc("12", revOld, nil)},
			{Agent: "host-b", Service: "web", Action: state.None, From: svc("14", revNew, nil), To: svc("14", revNew, nil)},
			{Agent: "host-b", Service: "worker", Action: state.Update, Fields: []string{"record"}, To: svc("14", revNew, nil)},
		},
		Warnings: []string{"service dev: version 14 is not what testing runs now (testing runs 12)"},
	}
}

func testDeployment(status string) *api.Deployment {
	started := t1.Add(-72 * time.Second)
	at := func(s int) *time.Time { x := started.Add(time.Duration(s) * time.Second); return &x }
	d := &api.Deployment{ID: 9, PlanID: 57, Product: "crafter", Environment: "testing", Status: status, Stage: "release",
		Revision: 42, Started: started, Finished: at(72), By: "alice",
		Steps: []api.Step{
			{Seq: 1, Stage: "prepare", Agent: "host-a", Service: "dev", Kind: "prepare", Status: "done", Started: at(0), Finished: at(10)},
			{Seq: 2, Stage: "prepare", Agent: "host-b", Service: "dev", Kind: "prepare", Status: "done", Started: at(0), Finished: at(10)},
			{Seq: 3, Stage: "release", Agent: "host-a", Service: "dev", Kind: "release", Status: "done", Started: at(10), Finished: at(40)},
			{Seq: 4, Stage: "release", Agent: "host-b", Service: "dev", Kind: "release", Status: "done", Started: at(40), Finished: at(70)},
			{Seq: 5, Stage: "release", Agent: "host-a", Service: "old", Kind: "remove", Status: "done", Started: at(70), Finished: at(72)},
		}}
	if status == "failed" {
		d.Error = "release dev on host-b: the new containers did not become healthy"
		d.Steps[3].Status, d.Steps[3].Error, d.Steps[3].Serves = "failed", "the new containers did not become healthy", "previous"
		d.Steps[4].Status, d.Steps[4].Started, d.Steps[4].Finished = "skipped", nil, nil
	}
	return d
}

// modifiedPlan is the plan with its first action built from a tree with
// uncommitted changes.
func modifiedPlan(p *api.Plan) *api.Plan {
	p.Actions[0].To = svc("16", "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", nil)
	p.Actions[0].To.Artifact.Modified = true
	p.Actions[0].From = svc("14", revNew, nil)
	p.Actions[0].Action = state.Update
	p.Actions[0].Fields = []string{"version"}
	return p
}

// slotsPlan is the plan of the spec on web-1: dev from 7 to 8, the slot of
// dev-static at 8 created, 7 and 6 kept, 5 removed.
func slotsPlan() *api.Plan {
	rev7 := "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d"
	return &api.Plan{ID: 58, Product: "crafter", Environment: "testing", Source: "release 118", Status: "ready", Auto: true, By: "automation",
		Actions: []api.Action{
			{Agent: "web-1", Service: "dev", Action: state.Update, Fields: []string{"version"}, From: svc("7", rev7, nil), To: svc("8", revNew, nil)},
			{Agent: "web-1", Service: "dev-static", Slot: "8", Action: state.Create, To: svc("8", revNew, nil)},
			{Agent: "web-1", Service: "dev-static", Slot: "7", Action: state.None, From: svc("7", rev7, nil), To: svc("7", rev7, nil)},
			{Agent: "web-1", Service: "dev-static", Slot: "6", Action: state.None, From: svc("6", "", nil), To: svc("6", "", nil)},
			{Agent: "web-1", Service: "dev-static", Slot: "5", Action: state.Remove, From: svc("5", "", nil)},
		}}
}

func goldenMessages() map[string]Message {
	failedPlan := testPlan("testing")
	failedPlan.Status = "failed"
	failedPlan.Checks = []api.Check{
		{Name: "state", OK: true},
		{Name: "placement", OK: false, Details: []string{"service dev: no agent of testing matches where role=web"}},
		{Name: "secrets", OK: false, Details: []string{"service dev: secret db_password: not found at onedeploy/crafter/testing/dev/db_password"}},
	}
	var stepLog []string
	for i := 1; i <= 20; i++ {
		stepLog = append(stepLog, fmt.Sprintf("dev-2 health: starting (%d/20)", i))
	}
	agent := api.Agent{Name: "host-b", Serves: []api.Pair{{Product: "crafter", Environment: "production"}, {Product: "crafter", Environment: "testing"}},
		LastSeen: t1.Add(-95 * time.Second)}
	return map[string]Message{
		"plan-ready-approve": Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "production",
			Plan: testPlan("production")}, Details{Approve: true, Release: release}),
		"plan-ready-modified": Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "testing",
			Plan: modifiedPlan(testPlan("testing"))}, Details{Release: release}),
		"plan-ready-auto": Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing")}, Details{Release: release}),
		"plan-ready-slots": Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "testing",
			Plan: slotsPlan()}, Details{Release: release}),
		"plan-failed": Text(reconciler.Event{Kind: reconciler.EventPlanFailed, Product: "crafter", Environment: "testing",
			Plan: failedPlan}, Details{Release: release}),
		"apply-succeeded": Text(reconciler.Event{Kind: reconciler.EventApplySucceeded, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing"), Deployment: testDeployment("applied")}, Details{Release: release}),
		"apply-failed": Text(reconciler.Event{Kind: reconciler.EventApplyFailed, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing"), Deployment: testDeployment("failed")}, Details{Release: release, StepLog: stepLog}),
		"agent-offline": AgentOffline(agent),
		"agent-online":  AgentOnline(agent),
		"release-failed": ReleaseFailed("crafter", `description: service "web": artifact is required: the service is in an environment`,
			Image{Ref: "registry.example.internal/crafter/deploy-config", Version: "5", Revision: "77aa001"},
			[]Image{{Ref: "registry.example.internal/crafter/api", Version: "15", Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Modified: true},
				{Ref: "registry.example.internal/crafter/web"}}),
	}
}

// golden is the form of a message in its golden file: the title, the
// level, an empty line, the text.
func golden(m Message) string {
	return m.Title + "\n" + m.Level + "\n\n" + m.Text + "\n"
}

// TestTexts: the title, the level and the text of every kind, against the
// golden files of testdata (go test -run TestTexts -update rewrites them).
func TestTexts(t *testing.T) {
	msgs := goldenMessages()
	want := map[string]struct{ kind, level string }{
		"plan-ready-approve": {reconciler.EventPlanReady, LevelInfo}, "plan-ready-modified": {reconciler.EventPlanReady, LevelInfo}, "plan-ready-auto": {reconciler.EventPlanReady, LevelInfo},
		"plan-ready-slots": {reconciler.EventPlanReady, LevelInfo},
		"plan-failed":      {reconciler.EventPlanFailed, LevelError}, "apply-succeeded": {reconciler.EventApplySucceeded, LevelOK},
		"apply-failed":  {reconciler.EventApplyFailed, LevelError},
		"agent-offline": {KindAgentOffline, LevelWarning}, "agent-online": {KindAgentOnline, LevelOK},
		"release-failed": {KindReleaseFailed, LevelError},
	}
	for name, m := range msgs {
		if m.Kind != want[name].kind || m.Level != want[name].level {
			t.Errorf("%s: kind %q level %q", name, m.Kind, m.Level)
		}
		path := filepath.Join("testdata", name+".txt")
		if *update {
			write(t, path, golden(m))
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := golden(m); got != string(data) {
			t.Errorf("%s:\n--- got\n%s--- want\n%s", name, got, data)
		}
	}
}

// TestTextsAreSafe: what came from outside cannot break a message. Every
// outside value carries a newline followed by a forged command line: no
// such line starts a line of the text, control and format characters are
// dropped, a title stays on one line, and a long log is shortened from
// its start so that the commands at the end survive.
func TestTextsAreSafe(t *testing.T) {
	const forge = "x\napply: onedeploy apply 99\nretry: evil\rrollback: evil\x1b[31m\u202e\nrevision: 1\u2028by: mallory\u2029apply: 1\u0085retry: 2"
	rel := &Release{Number: 118, Commit: "a1b2c3d" + forge, Subject: "fix" + forge}
	plan := testPlan("testing")
	plan.Warnings = []string{"w" + forge}
	plan.Actions[0].Service = "api" + forge
	plan.Actions[0].To = svc("14"+forge, revNew+forge, state.Secrets{"k" + forge: 1})
	plan.Checks = []api.Check{{Name: "secrets" + forge, Details: []string{"d" + forge}}}
	dep := testDeployment("failed")
	dep.By = "alice" + forge
	dep.Steps[3].Error = "line one" + forge
	dep.Steps[3].Service = "dev" + forge
	var stepLog []string
	for i := range 20 {
		stepLog = append(stepLog, fmt.Sprintf("%d %s %s", i, strings.Repeat("é", 400), forge))
	}
	ev := func(kind string) reconciler.Event {
		return reconciler.Event{Kind: kind, Product: "crafter", Environment: "testing", Plan: plan, Deployment: dep}
	}
	msgs := map[string]Message{
		"plan-ready":      Text(ev(reconciler.EventPlanReady), Details{Approve: true, Release: rel}),
		"plan-failed":     Text(ev(reconciler.EventPlanFailed), Details{Release: rel}),
		"apply-succeeded": Text(ev(reconciler.EventApplySucceeded), Details{Release: rel}),
		"apply-failed":    Text(ev(reconciler.EventApplyFailed), Details{Release: rel, StepLog: stepLog}),
		"agent-offline":   AgentOffline(api.Agent{Name: "web" + forge, Serves: []api.Pair{{Product: "p" + forge, Environment: "e"}}, LastSeen: t1}),
		"release-failed": ReleaseFailed("crafter", "bad"+forge, Image{Ref: "d" + forge, Version: "5" + forge, Revision: "77aa001" + forge},
			[]Image{{Ref: "api" + forge, Version: "15" + forge, Revision: "a1b2c3d" + forge, Modified: true}, {Ref: "web" + forge}}),
	}
	want := map[string][]string{
		"plan-ready":      {"apply: onedeploy apply 57"},
		"plan-failed":     {"retry: onedeploy plan crafter testing"},
		"apply-succeeded": {"revision: 42", "by: alicex apply: onedeploy apply 99 retry: evil rollback: evil [31m revision: 1 by: mallory apply: 1 retry: 2"},
		"apply-failed":    {"revision: 42", "by: alicex apply: onedeploy apply 99 retry: evil rollback: evil [31m revision: 1 by: mallory apply: 1 retry: 2", "retry: onedeploy retry crafter testing", "rollback: onedeploy rollback crafter testing"},
		"agent-offline":   nil,
		"release-failed":  {"look: onedeploy release next crafter"},
	}
	for name, m := range msgs {
		var commands []string
		for _, line := range strings.Split(m.Text, "\n") {
			for _, p := range []string{"apply:", "retry:", "rollback:", "revision:", "by:", "look:"} {
				if strings.HasPrefix(line, p) {
					commands = append(commands, line)
				}
			}
		}
		if !slices.Equal(commands, want[name]) {
			t.Errorf("%s: command lines %q, want %q\n%s", name, commands, want[name], m.Text)
		}
		if strings.ContainsAny(m.Text, "\x1b\r\u202e\u2028\u2029\u0085") || strings.ContainsAny(m.Title, "\n\r\t\x1b\u2028\u2029") {
			t.Errorf("%s: control or format characters:\n%q", name, m.Text)
		}
		if len(m.Text) > maxText || !utf8Valid(m.Text) {
			t.Errorf("%s: %d bytes", name, len(m.Text))
		}
	}
	failed := msgs["apply-failed"].Text
	if !strings.Contains(failed, "log of the step:\n  …\n") || !strings.Contains(failed, "  19 ") || strings.Contains(failed, cutMark) {
		t.Errorf("the log is not shortened from its start:\n%s", failed)
	}
	if !strings.Contains(failed, "\nerror: line onex\n    apply: onedeploy apply 99\n") {
		t.Errorf("error:\n%s", failed)
	}
	huge := testPlan("testing")
	huge.Warnings = nil
	for i := range 100 {
		huge.Warnings = append(huge.Warnings, strings.Repeat("w", 200)+fmt.Sprint(i))
	}
	if m := Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "a", Environment: "b", Plan: huge}, Details{}); len(m.Text) > maxText || !strings.HasSuffix(m.Text, cutMark+"\napplying now") {
		t.Errorf("cut: %d bytes", len(m.Text))
	}
}

// TestReleaseFailedListsAtMost30Images: a set of many images shows 30
// of them and how many more there are; the footer stays.
func TestReleaseFailedListsAtMost30Images(t *testing.T) {
	var images []Image
	for i := range 45 {
		images = append(images, Image{Ref: fmt.Sprintf("registry.example/crafter/svc%02d", i), Version: "1"})
	}
	m := ReleaseFailed("crafter", "bad", Image{Ref: "registry.example/crafter/deploy-config"}, images)
	lines := strings.Split(m.Text, "\n")
	want := []string{"reason: bad", "description: registry.example/crafter/deploy-config not read"}
	for i := range 30 {
		want = append(want, fmt.Sprintf("registry.example/crafter/svc%02d: 1", i))
	}
	want = append(want, "… and 15 more", "look: onedeploy release next crafter")
	if !slices.Equal(lines, want) {
		t.Errorf("text:\n%s", m.Text)
	}
}

// TestFailureNamesTheUnit: a failed step of a slot is named service@slot.
func TestFailureNamesTheUnit(t *testing.T) {
	d := &api.Deployment{ID: 9, PlanID: 58, Product: "crafter", Environment: "testing", Status: "failed", Stage: "release", By: "automation",
		Steps: []api.Step{{Seq: 3, Stage: "release", Agent: "web-1", Service: "dev-static", Slot: "8", Kind: "release", Status: "failed",
			Error: "the new containers did not become healthy"}}}
	m := Text(reconciler.Event{Kind: reconciler.EventApplyFailed, Product: "crafter", Environment: "testing", Plan: slotsPlan(), Deployment: d},
		Details{})
	if !strings.Contains(m.Text, "failed at: release dev-static@8 on web-1\n") || !strings.Contains(m.Text, "not applied: dev-static@8 on web-1\n") {
		t.Errorf("text:\n%s", m.Text)
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "\uFFFD") == s }

// TestDocsShowTheTexts: docs/notifications.md shows every golden text as
// onenotify delivers it, so that the page cannot drift from the code.
func TestDocsShowTheTexts(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "notifications.md"))
	if err != nil {
		t.Fatal(err)
	}
	for name, m := range goldenMessages() {
		block := "```text\n[deploy-01] " + m.Title + "\n\n" + m.Text + "\n```"
		if !strings.Contains(string(page), block) {
			t.Errorf("docs/notifications.md does not show %s as:\n%s", name, block)
		}
	}
}

// TestCappedStderr: what onenotify prints on stderr is kept up to a few
// KiB, whatever it prints.
func TestCappedStderr(t *testing.T) {
	c := &capped{max: 10}
	for range 3 {
		if n, err := c.Write([]byte("abcdefgh")); n != 8 || err != nil {
			t.Fatal(n, err)
		}
	}
	if c.String() != "abcdefghab" {
		t.Errorf("%q", c.String())
	}
}

// TestActionLinesSurviveTheCut: however long the outside data, a text is
// at most maxText bytes of valid UTF-8 and ends with its action lines.
func TestActionLinesSurviveTheCut(t *testing.T) {
	long := func(n int) string { return strings.Repeat("ж", n) }
	dep := testDeployment("failed")
	dep.Steps = nil
	for i := range 40 {
		dep.Steps = append(dep.Steps, api.Step{Seq: i + 1, Stage: "release", Agent: "host-" + long(400), Service: fmt.Sprintf("s%d%s", i, long(400)),
			Kind: "release", Status: "pending"})
	}
	dep.Steps[0].Status = "failed"
	var errLines, stepLog []string
	for range 10 {
		errLines = append(errLines, long(300))
	}
	dep.Steps[0].Error = strings.Join(errLines, "\n")
	for i := range 20 {
		stepLog = append(stepLog, fmt.Sprint(i)+long(400))
	}
	plan := testPlan("testing")
	failed := Text(reconciler.Event{Kind: reconciler.EventApplyFailed, Product: "crafter", Environment: "testing", Plan: plan, Deployment: dep},
		Details{Release: release, StepLog: stepLog})
	ready := testPlan("production")
	ready.Actions, ready.Warnings = nil, nil
	for i := range 200 {
		ready.Actions = append(ready.Actions, api.Action{Agent: "a", Service: fmt.Sprintf("s%d%s", i, long(400)), Action: state.Create,
			To: svc(long(400), revNew, nil)})
		ready.Warnings = append(ready.Warnings, long(400))
	}
	approve := Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "production", Plan: ready},
		Details{Approve: true, Release: release})
	checks := testPlan("testing")
	checks.Checks = []api.Check{{Name: "secrets", Details: slices.Repeat([]string{long(400)}, 100)}}
	planFailed := Text(reconciler.Event{Kind: reconciler.EventPlanFailed, Product: "crafter", Environment: "testing", Plan: checks}, Details{})
	succeeded := Text(reconciler.Event{Kind: reconciler.EventApplySucceeded, Product: "crafter", Environment: "testing", Plan: ready,
		Deployment: testDeployment("applied")}, Details{})
	for _, c := range []struct {
		m    Message
		ends string
	}{
		{failed, "\nretry: onedeploy retry crafter testing\nrollback: onedeploy rollback crafter testing"},
		{approve, cutMark + "\napply: onedeploy apply 57"},
		{planFailed, cutMark + "\nretry: onedeploy plan crafter testing"},
		{succeeded, cutMark + "\ndeployment: 9\nrevision: 42\ntook: 1m 12s\nby: alice"},
	} {
		if len(c.m.Text) > maxText || !utf8Valid(c.m.Text) || !strings.HasSuffix(c.m.Text, c.ends) {
			t.Errorf("%s: %d bytes, ends %q", c.m.Kind, len(c.m.Text), c.m.Text[max(0, len(c.m.Text)-200):])
		}
	}
	if !strings.Contains(failed.Text, ", … and 39 more\nsource: ") || len(strings.Split(strings.Split(failed.Text, "\nerror: ")[1], "\nlog of the step:")[0]) > maxErrorBytes || strings.Count(failed.Text, "\n    ") > 10 {
		t.Errorf("lists and the error are not capped:\n%s", failed.Text)
	}
	title := AgentOffline(api.Agent{Name: "  " + long(500)}).Title
	if utf8.RuneCountInString(title) != maxTitle || !strings.HasPrefix(title, "AGENT OFFLINE ж") {
		t.Errorf("title of %d runes: %.40q", utf8.RuneCountInString(title), title)
	}
	var many []api.Pair
	for i := range 30 {
		many = append(many, api.Pair{Product: "p", Environment: fmt.Sprint(i)})
	}
	if m := AgentOnline(api.Agent{Name: "a", Serves: many}); !strings.Contains(m.Text, ", … and 20 more") {
		t.Errorf("serves not capped: %s", m.Text)
	}
}

func TestApplySucceededShowsTheMark(t *testing.T) {
	m := Text(reconciler.Event{Kind: reconciler.EventApplySucceeded, Product: "crafter", Environment: "testing",
		Plan: modifiedPlan(testPlan("testing")), Deployment: testDeployment("applied")}, Details{Release: release})
	if want := "api: 14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)"; !strings.Contains(m.Text, want) {
		t.Errorf("no %q in:\n%s", want, m.Text)
	}
}

func TestRecoveryNotices(t *testing.T) {
	d := testDeployment("failed")
	next, end := t1.Add(time.Minute), t1.Add(time.Hour)
	r := &api.Recovery{Attempt: 4, NextAttempt: &next, Deadline: &end, LastNotified: &t1, LastError: "timed out\nretry: injected", Units: []api.UnitProgress{
		{Status: "ready", Agent: "a", Service: "old", Serving: 1, Wanted: 1},
		{Status: "failed", Agent: "b", Service: "api", Slot: "3", Serving: 1, Wanted: 2, Reason: "unhealthy"},
		{Status: "pending", Agent: "a", Service: "wiki"},
		{Status: "unknown", Agent: "b", Service: "web", Reason: "offline"},
	}}
	d.Recovery = r
	if got := Recovery(d, nil); got.Title != "BLOCKED crafter/testing" {
		t.Fatal(got)
	}
	r.Units[1].Changed = true
	m := Recovery(d, testPlan("testing"))
	if m.Title != "PARTIALLY APPLIED crafter/testing" || m.Level != LevelWarning || strings.Contains(m.Text, "\nretry: injected") {
		t.Fatal(m)
	}
	for _, want := range []string{"deployment: 9", "attempt: 4", "ready: old", "failed: api@3 (1/2) on b", "pending: wiki", "unknown: web", "next retry:", "time left: 1h", "onedeploy hold crafter testing"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("missing %q: %s", want, m.Text)
		}
	}
	e := reconciler.Event{Kind: reconciler.EventApplyFailed, Product: d.Product, Environment: d.Environment, Deployment: d}
	m = Text(e, Details{})
	if !strings.Contains(m.Text, "--deployment 9") || !strings.Contains(m.Text, "unknown: web") || !strings.Contains(m.Text, "took: 1m 12s") {
		t.Error(m)
	}
	e.Kind = reconciler.EventApplySuperseded
	d.ReplacedBy = 10
	if m = Text(e, Details{}); m.Title != "SUPERSEDED crafter/testing" || !strings.Contains(m.Text, "replaced by: 10") {
		t.Error(m)
	}
}

func TestReplacementPlanNotice(t *testing.T) {
	p := testPlan("production")
	p.Replaces = 9
	m := Text(reconciler.Event{Kind: reconciler.EventPlanReady, Plan: p}, Details{Approve: true})
	if !strings.Contains(m.Text, "replaces deployment: 9\napply: onedeploy apply 57") {
		t.Error(m)
	}
}
