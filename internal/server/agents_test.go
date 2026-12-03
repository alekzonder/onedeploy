package server

import (
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestAgentsDisableEnable(t *testing.T) {
	e := newEnv(t)
	e.register("web2", crafterTesting)
	e.register("web1", crafterTesting)
	code, body := e.do("GET", "/api/v1/agents", e.user, nil)
	var list []api.Agent
	decode(t, body, &list)
	if code != 200 || len(list) != 2 || list[0].Name != "web1" || !list[0].Online || list[0].Disabled {
		t.Fatalf("agents: %d %s", code, body)
	}

	code, body = e.do("POST", "/api/v1/agents/web1/disable", e.user, nil)
	var a api.Agent
	decode(t, body, &a)
	if code != 200 || a.Name != "web1" || !a.Disabled {
		t.Fatalf("disable: %d %s", code, body)
	}
	if got, _ := e.st.Agent("web1"); !got.Disabled {
		t.Error("not disabled in the store")
	}
	code, body = e.do("POST", "/api/v1/agents/web1/enable", e.user, nil)
	a = api.Agent{}
	decode(t, body, &a)
	if code != 200 || a.Disabled {
		t.Fatalf("enable: %d %s", code, body)
	}
	if code, body = e.do("POST", "/api/v1/agents/nope/disable", e.user, nil); code != 404 || errorOf(t, body).Error != "there is no agent nope" {
		t.Errorf("unknown: %d %s", code, body)
	}
	if code, _ = e.do("POST", "/api/v1/agents/web1/disable", e.agent, nil); code != 403 {
		t.Errorf("agent token: %d", code)
	}

	entries, err := e.st.AuditEntries("", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		action, detail string
		ok             bool
	}{
		{"agent.disable", "an agent token may not call POST /api/v1/agents/web1/disable", false},
		{"agent.disable", "there is no agent nope", false},
		{"agent.enable", "agent web1 enabled", true},
		{"agent.disable", "agent web1 disabled", true},
	}
	if len(entries) != len(want) {
		t.Fatalf("audit %+v", entries)
	}
	for i, w := range want {
		if got := entries[i]; got.Action != w.action || got.Detail != w.detail || got.OK != w.ok {
			t.Errorf("audit %d: %+v, want %+v", i, got, w)
		}
	}
}
