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
	if !slices.Equal(Kinds, config.NotifyKinds) {
		t.Errorf("notify %q, config %q", Kinds, config.NotifyKinds)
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
	if strings.Contains(text, strings.Repeat("y", 600)) || strings.Contains(text, "\x1b") {
		t.Errorf("stderr is not cut or not escaped:\n%.300s", text)
	}

	// Exit code 1: queued by onenotify, delivered with its next run.
	write(t, filepath.Join(dir, "exit"), "1")
	s.Send(context.Background(), m)
	if strings.Count(buf.String(), "level=WARN") != 1 {
		t.Errorf("exit 1 is a warning:\n%s", buf.String())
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
		Warnings: []string{"service dev: version 14 has not run on testing (testing has 12)"},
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
		"plan-ready-auto": Text(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing")}, Details{Release: release}),
		"plan-failed": Text(reconciler.Event{Kind: reconciler.EventPlanFailed, Product: "crafter", Environment: "testing",
			Plan: failedPlan}, Details{Release: release}),
		"apply-succeeded": Text(reconciler.Event{Kind: reconciler.EventApplySucceeded, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing"), Deployment: testDeployment("applied")}, Details{Release: release}),
		"apply-failed": Text(reconciler.Event{Kind: reconciler.EventApplyFailed, Product: "crafter", Environment: "testing",
			Plan: testPlan("testing"), Deployment: testDeployment("failed")}, Details{Release: release, StepLog: stepLog}),
		"release-rejected": ReleaseRejected("crafter", 119, "artifacts: service dev: no artifact with module docker",
			&Release{Number: 119, Commit: release.Commit, Subject: "add the dev service"}),
		"agent-offline": AgentOffline(agent),
		"agent-online":  AgentOnline(agent),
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
		"plan-ready-approve": {reconciler.EventPlanReady, LevelInfo}, "plan-ready-auto": {reconciler.EventPlanReady, LevelInfo},
		"plan-failed": {reconciler.EventPlanFailed, LevelError}, "apply-succeeded": {reconciler.EventApplySucceeded, LevelOK},
		"apply-failed": {reconciler.EventApplyFailed, LevelError}, "release-rejected": {KindReleaseRejected, LevelError},
		"agent-offline": {KindAgentOffline, LevelWarning}, "agent-online": {KindAgentOnline, LevelOK},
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

// TestTextsAreSafe: what came from outside cannot break a message: control
// characters are dropped from the text (newlines and tabs stay), a title
// stays on one line, a long text is cut.
func TestTextsAreSafe(t *testing.T) {
	m := ReleaseRejected("crafter", 3, "bad\x1b[31m doc\r\nline two\x00\tend", &Release{Number: 3, Commit: "zz\nTITLE", Subject: "s\x07"})
	if strings.ContainsAny(m.Text, "\x1b\x00\x07\r") || !strings.Contains(m.Text, "line two\tend") {
		t.Errorf("text %q", m.Text)
	}
	a := AgentOffline(api.Agent{Name: "web\n1", LastSeen: t1})
	if strings.ContainsAny(a.Title, "\n\r\t") {
		t.Errorf("title %q", a.Title)
	}
	long := ReleaseRejected("crafter", 4, strings.Repeat("é", 5000), nil)
	if len(long.Text) > maxText || !strings.HasSuffix(long.Text, "\n… (cut)") || !utf8Valid(long.Text) {
		t.Errorf("cut: %d bytes, ends %q", len(long.Text), long.Text[len(long.Text)-20:])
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
