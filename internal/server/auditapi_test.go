package server

import (
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestAuditEndpoint(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	e.hello()
	if code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")}); code != 201 {
		t.Fatalf("plan: %d %s", code, body)
	}
	if code, body := e.do("POST", "/api/v1/plans/1/cancel", e.user, nil); code != 200 {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if code, _ := e.do("POST", "/api/v1/plans/1/cancel", e.user, nil); code != 409 {
		t.Fatalf("cancel again: %d", code)
	}

	read := func(query string) []api.AuditEntry {
		t.Helper()
		code, body := e.do("GET", "/api/v1/audit"+query, e.user, nil)
		if code != 200 {
			t.Fatalf("%s: %d %s", query, code, body)
		}
		var out []api.AuditEntry
		decode(t, body, &out)
		return out
	}
	all := read("")
	var got []string
	for _, a := range all {
		got = append(got, strings.Join([]string{a.Token, a.TokenKind, a.Action, a.Product + "/" + a.Environment, a.Detail}, " "))
		if a.Time.IsZero() || a.Time.Location().String() != "UTC" {
			t.Errorf("time %v", a.Time)
		}
	}
	want := []string{
		"alice user plan.cancel crafter/testing plan 1 is cancelled: only a ready plan can be cancelled",
		"alice user plan.cancel crafter/testing plan 1 cancelled",
		"alice user plan.create crafter/testing plan 1 ready",
		"web1 agent agent.hello / version 1.2.3, serves crafter/testing",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("newest first:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if all[0].OK || !all[1].OK {
		t.Errorf("ok: %+v", all[:2])
	}
	if n := len(read("")); n != len(all) {
		t.Errorf("reading the audit log was audited: %d entries, then %d", len(all), n)
	}
	if got := read("?limit=2"); len(got) != 2 || got[0].Detail != all[0].Detail {
		t.Errorf("limit: %+v", got)
	}
	if got := read("?product=crafter&environment=testing"); len(got) != 3 {
		t.Errorf("filter: %+v", got)
	}
	if got := read("?product=flat683"); got == nil || len(got) != 0 {
		t.Errorf("empty: %#v", got)
	}
	for _, q := range []string{"?limit=0", "?limit=1001", "?limit=x"} {
		if code, body := e.do("GET", "/api/v1/audit"+q, e.user, nil); code != 400 || !strings.Contains(errorOf(t, body).Error, "limit") {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	for _, tok := range []string{e.agent, e.publisher} {
		if code, _ := e.do("GET", "/api/v1/audit", tok, nil); code != 403 {
			t.Errorf("a token other than a user's: %d", code)
		}
	}
	if code, _ := e.do("GET", "/api/v1/audit", "", nil); code != 401 {
		t.Errorf("no token: %d", code)
	}
}
