package store

import (
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestAuditFilter(t *testing.T) {
	s, _ := openTemp(t)
	s.now = func() time.Time { return t0.Add(time.Hour) }
	entries := []api.AuditEntry{
		{Time: t0, Token: "alice", TokenKind: "user", Action: "plan", Product: "shop", Environment: "prod", OK: true},
		{Token: "bob", Action: "apply", Product: "shop", Environment: "dev", Detail: "d", OK: false},
		{Token: "alice", Action: "release", Product: "blog", OK: true},
	}
	for _, e := range entries {
		if err := s.Audit(e); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.AuditEntries("", "", 0)
	if err != nil || len(all) != 3 || all[0].Action != "release" {
		t.Fatalf("%+v %v", all, err)
	}
	if !all[0].Time.Equal(t0.Add(time.Hour)) || !all[2].Time.Equal(t0) {
		t.Errorf("times %v %v", all[0].Time, all[2].Time)
	}
	shop, _ := s.AuditEntries("shop", "", 0)
	prod, _ := s.AuditEntries("shop", "prod", 0)
	one, _ := s.AuditEntries("", "", 1)
	if len(shop) != 2 || len(prod) != 1 || prod[0].Token != "alice" || prod[0].TokenKind != "user" || !prod[0].OK || len(one) != 1 {
		t.Errorf("%d %+v %d", len(shop), prod, len(one))
	}
	if shop[0].OK || shop[0].Detail != "d" {
		t.Errorf("%+v", shop[0])
	}
}
