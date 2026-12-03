package server

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/notify"
)

// recorder takes the notifications of a server in tests.
type recorder struct {
	mu   sync.Mutex
	msgs []notify.Message
}

func (r *recorder) Wants(string) bool { return true }

func (r *recorder) Post(m notify.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
}

func (r *recorder) titles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.msgs {
		out = append(out, m.Title)
	}
	return out
}

func (r *recorder) all() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

func (e *env) recordNotifications() *recorder {
	r := &recorder{}
	e.s.notes = r
	return r
}

// TestPresenceEvents: the first look notes who is online and tells
// nobody; an agent that goes silent is told about once as offline, and
// once as online when it is back, however often the presence is looked
// at; a flapping agent gives one event per real change. After a restart
// an agent is not told about until it stayed silent agent_timeout after
// the start, and then once.
func TestPresenceEvents(t *testing.T) {
	e := newEnv(t)
	rec := e.recordNotifications()
	e.withAutomation()
	e.hello()
	e.s.sweepPresence()
	if got := rec.titles(); len(got) != 0 {
		t.Fatalf("the first look told %q", got)
	}
	e.clock.Advance(e.cfg.AgentTimeout + time.Second)
	for range 3 {
		e.s.sweepPresence()
	}
	e.hello()
	for range 3 {
		e.s.sweepPresence()
	}
	want := []string{"AGENT OFFLINE web1", "AGENT ONLINE web1"}
	if got := rec.titles(); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	msgs := rec.all()
	if msgs[0].Kind != notify.KindAgentOffline || msgs[0].Level != notify.LevelWarning ||
		msgs[0].Text != "serves: crafter/testing\nlast seen: 2026-12-03 10:00:00 UTC" {
		t.Errorf("offline: %+v", msgs[0])
	}
	if msgs[1].Kind != notify.KindAgentOnline || msgs[1].Level != notify.LevelOK ||
		msgs[1].Text != "serves: crafter/testing\nlast seen: 2026-12-03 10:00:04 UTC" {
		t.Errorf("online: %+v", msgs[1])
	}
	for range 2 { // flapping
		e.clock.Advance(e.cfg.AgentTimeout + time.Second)
		e.s.sweepPresence()
		e.s.sweepPresence()
		e.hello()
		e.s.sweepPresence()
	}
	want = append(want, "AGENT OFFLINE web1", "AGENT ONLINE web1", "AGENT OFFLINE web1", "AGENT ONLINE web1")
	if got := rec.titles(); !slices.Equal(got, want) {
		t.Fatalf("flapping: got %q, want %q", got, want)
	}

	// A restart, long after the agent was last seen: it is online until
	// agent_timeout after the start, then told about once.
	e.clock.Advance(time.Hour)
	e.s.presMu.Lock()
	e.s.presKnown = nil
	e.s.presMu.Unlock()
	e.s.queue.Start()
	e.s.sweepPresence()
	e.clock.Advance(e.cfg.AgentTimeout / 2)
	e.s.sweepPresence()
	if got := rec.titles(); len(got) != len(want) {
		t.Fatalf("after the restart: %q", got[len(want):])
	}
	e.clock.Advance(e.cfg.AgentTimeout)
	e.s.sweepPresence()
	e.s.sweepPresence()
	if got := rec.titles(); !slices.Equal(got[len(want):], []string{"AGENT OFFLINE web1"}) {
		t.Fatalf("silent after the restart: %q", got[len(want):])
	}
}

// TestPresenceSweepInterval: the presence is looked at every heartbeat,
// but at least every 10 seconds.
func TestPresenceSweepInterval(t *testing.T) {
	for _, c := range []struct{ heartbeat, want time.Duration }{
		{30 * time.Second, 10 * time.Second}, {time.Second, time.Second}, {0, time.Second},
	} {
		if got := sweepEvery(c.heartbeat); got != c.want {
			t.Errorf("%s: %s", c.heartbeat, got)
		}
	}
}

// TestPresenceIsLogged: the transitions are in the log whether or not
// notifications are on.
func TestPresenceIsLogged(t *testing.T) {
	e := newEnv(t)
	e.hello()
	e.clock.Advance(e.cfg.AgentTimeout + time.Second)
	e.s.sweepPresence()
	if !strings.Contains(e.logText(), `msg="agent went offline" agent=web1`) {
		t.Errorf("log:\n%s", e.logText())
	}
}

// TestDisabledAgentIsNotNotified: disabling an agent and enabling it again
// are an operator's acts: they are logged and trigger its pairs, but are
// not notified; afterwards the agent is told about by the ordinary rule.
func TestDisabledAgentIsNotNotified(t *testing.T) {
	e := newEnv(t)
	rec := e.recordNotifications()
	auto := e.withAutomation()
	e.hello()
	e.s.sweepPresence()
	if code, body := e.do("POST", "/api/v1/agents/web1/disable", e.user, nil); code != 200 {
		t.Fatalf("disable: %d %s", code, body)
	}
	e.s.sweepPresence()
	if code, body := e.do("POST", "/api/v1/agents/web1/enable", e.user, nil); code != 200 {
		t.Fatalf("enable: %d %s", code, body)
	}
	e.s.sweepPresence()
	e.s.sweepPresence()
	if got := rec.titles(); len(got) != 0 {
		t.Fatalf("disable and enable told %q", got)
	}
	if !strings.Contains(e.logText(), `msg="agent went offline" agent=web1`) || !strings.Contains(e.logText(), `msg="agent came online" agent=web1`) {
		t.Errorf("not logged:\n%s", e.logText())
	}
	if _, triggers := auto.calls(); len(triggers) < 2 {
		t.Errorf("triggers %q", triggers)
	}
	e.clock.Advance(e.cfg.AgentTimeout + time.Second)
	e.s.sweepPresence()
	if got := rec.titles(); !slices.Equal(got, []string{"AGENT OFFLINE web1"}) {
		t.Errorf("after the enable: %q", got)
	}
}
