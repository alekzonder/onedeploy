package store

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestTokenRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	pairs := []api.Pair{{Product: "p", Environment: "e"}}
	plain, tok, err := s.CreateToken(KindAgent, "web-1", pairs)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^od_[0-9a-f]{40}$`).MatchString(plain) {
		t.Fatalf("plain %q", plain)
	}
	got, err := s.LookupToken(plain)
	if err != nil || got == nil {
		t.Fatalf("lookup: %v %v", got, err)
	}
	if got.ID != tok.ID || got.Kind != KindAgent || got.Name != "web-1" || len(got.Pairs) != 1 || got.Pairs[0] != pairs[0] || got.Revoked != nil {
		t.Errorf("got %+v", got)
	}
	if got, err := s.LookupToken("od_" + strings.Repeat("0", 40)); err != nil || got != nil {
		t.Errorf("wrong token: %v %v", got, err)
	}
	rows, err := s.db.Query(`SELECT kind, name, hash, pairs FROM tokens`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k, n, h, p string
		if err := rows.Scan(&k, &n, &h, &p); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(k+n+h+p, plain) || strings.Contains(h, "od_") || len(h) != 64 {
			t.Errorf("row holds the plain text or a bad hash: %q", h)
		}
	}
}

func TestRevokedTokenIsUnknown(t *testing.T) {
	s, _ := openTemp(t)
	plain, tok, err := s.CreateToken(KindUser, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LookupToken(plain); err != nil || got != nil {
		t.Errorf("lookup after revoke: %v %v", got, err)
	}
	if err := s.RevokeToken(tok.ID); err == nil || !strings.Contains(err.Error(), "1") {
		t.Errorf("second revoke: %v", err)
	}
	if err := s.RevokeToken(42); err == nil || !strings.Contains(err.Error(), "42") {
		t.Errorf("unknown revoke: %v", err)
	}
	list, err := s.ListTokens()
	if err != nil || len(list) != 1 || list[0].Revoked == nil {
		t.Errorf("list: %+v %v", list, err)
	}
	// the name is free again after a revoke
	if _, _, err := s.CreateToken(KindUser, "alice", nil); err != nil {
		t.Errorf("recreate: %v", err)
	}
	if _, _, err := s.CreateToken(KindUser, "alice", nil); err == nil {
		t.Error("duplicate name of a live token of the same kind")
	}
	if _, _, err := s.CreateToken(KindPublisher, "alice", nil); err != nil {
		t.Errorf("same name, other kind: %v", err)
	}
}

func TestRevokeAgentTokenDeletesAgent(t *testing.T) {
	s, _ := openTemp(t)
	_, tok, err := s.CreateToken(KindAgent, "web-1", []api.Pair{{Product: "p", Environment: "e"}})
	if err != nil {
		t.Fatal(err)
	}
	mustExec := func(q string) {
		t.Helper()
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO agents(name, version, serves, labels, modules, registered, last_seen, disabled)
		VALUES ('web-1','1','[]','{}','[]','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',0)`)
	mustExec(`INSERT INTO agent_services(agent, product, environment, service, module, released, status, status_error, updated)
		VALUES ('web-1','p','e','web','docker','{}','{}','','2026-01-01T00:00:00Z')`)
	if err := s.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM agents) + (SELECT COUNT(*) FROM agent_services)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left: %d %v", n, err)
	}
}

func TestDuplicateLiveTokenNameIsReadable(t *testing.T) {
	s, _ := openTemp(t)
	if _, _, err := s.CreateToken(KindUser, "alice", nil); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.CreateToken(KindUser, "alice", nil)
	want := `a user token named "alice" already exists; revoke it first`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
	if _, _, err := s.CreateToken(KindAgent, "alice", nil); err != nil {
		t.Fatalf("another kind: %v", err)
	}
}

func TestTokenTimesUseTheClock(t *testing.T) {
	s, _ := openTemp(t)
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	_, tok, err := s.CreateToken(KindUser, "alice", nil)
	if err != nil || !tok.Created.Equal(clock) {
		t.Fatalf("%+v %v", tok, err)
	}
	clock = clock.Add(time.Hour)
	if err := s.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListTokens()
	if list[0].Revoked == nil || !list[0].Revoked.Equal(clock) {
		t.Fatalf("%+v", list[0])
	}
}
