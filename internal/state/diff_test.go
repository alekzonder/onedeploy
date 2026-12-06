package state

import (
	"encoding/json"
	"reflect"
	"testing"
)

func svc(version string) Service {
	return Service{Module: "docker", Artifact: Artifact{Ref: "r", Version: version, Revision: "9f8e7d6c5b4a"}, Params: map[string]any{"replicas": json.Number("1"), "env": "a"}}
}

func TestDiff(t *testing.T) {
	from := map[string]Service{"old": svc("5"), "same": svc("1"), "rev": svc("1"), "ver": svc("14"), "par": svc("1"), "sec": svc("1"), "whe": svc("1")}
	to := map[string]Service{"new": svc("3"), "same": svc("1"), "rev": svc("1"), "ver": svc("12"), "par": svc("1"), "sec": svc("1"), "whe": svc("1")}
	r := to["rev"]
	r.Artifact.Revision = "other"
	to["rev"] = r
	p := to["par"]
	p.Params = map[string]any{"replicas": json.Number("2"), "env": "b"}
	to["par"] = p
	s := from["sec"]
	s.Secrets = Secrets{"db": 3}
	from["sec"] = s
	s.Secrets = Secrets{"db": 4}
	to["sec"] = s
	w := to["whe"]
	w.Where = map[string]string{"role": "web"}
	to["whe"] = w

	got := map[string]Change{}
	var order []string
	for _, c := range Diff(from, to) {
		got[c.Service] = c
		order = append(order, c.Service)
	}
	if !reflect.DeepEqual(order, []string{"new", "old", "par", "rev", "same", "sec", "ver", "whe"}) {
		t.Fatalf("order: %v", order)
	}
	check := func(name string, a Action, f []string) {
		t.Helper()
		if got[name].Action != a || !reflect.DeepEqual(got[name].Fields, f) {
			t.Errorf("%s: %+v", name, got[name])
		}
	}
	check("new", Create, nil)
	check("old", Remove, nil)
	check("same", None, nil)
	check("rev", None, nil)
	check("ver", Update, []string{"version"})
	check("par", Update, []string{"params.env", "params.replicas"})
	check("sec", Update, []string{"secrets"})
	check("whe", Update, []string{"where"})
	if got["new"].From != nil || got["new"].To == nil || got["old"].To != nil || got["old"].From == nil {
		t.Error("From/To")
	}
}

func TestDiffParamsAddedRemovedAndModule(t *testing.T) {
	a, b := svc("1"), svc("1")
	b.Module = "command"
	b.Params = map[string]any{"replicas": json.Number("1"), "extra": true}
	c := Diff(map[string]Service{"x": a}, map[string]Service{"x": b})[0]
	if !reflect.DeepEqual(c.Fields, []string{"module", "params.env", "params.extra"}) {
		t.Fatalf("%v", c.Fields)
	}
}

func TestSummary(t *testing.T) {
	from, to := svc("14"), svc("12")
	to.Artifact.Revision = "4c1a0b2ffff"
	cases := []struct {
		c    Change
		want string
	}{
		{Change{Service: "dev", Action: Update, Fields: []string{"version"}, From: &from, To: &to}, "~ dev  14 (9f8e7d6) -> 12 (4c1a0b2)"},
		{Change{Service: "probe", Action: Create, To: &to}, "+ probe  12 (4c1a0b2)"},
		{Change{Service: "old", Action: Remove, From: &from}, "- old  14"},
		{Change{Service: "keep", Action: None, From: &from, To: &from}, "= keep  14 (9f8e7d6)"},
	}
	for _, tc := range cases {
		if got := tc.c.Summary(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
	noRev := svc("3")
	noRev.Artifact.Revision = ""
	if got := (Change{Service: "p", Action: Create, To: &noRev}).Summary(); got != "+ p  3" {
		t.Errorf("got %q", got)
	}
	a, b := svc("1"), svc("1")
	a.Secrets = Secrets{"db_password": 3, "gone": 1, "keep": 1}
	b.Secrets = Secrets{"db_password": 4, "new": 0, "keep": 1}
	b.Params = map[string]any{"replicas": json.Number("2"), "env": "a"}
	c := Diff(map[string]Service{"dev": a}, map[string]Service{"dev": b})[0]
	if got, want := c.Summary(), "~ dev  params.replicas, secrets: db_password 3 -> 4, secrets: -gone, secrets: +new"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	b.Artifact.Version = "2"
	c = Diff(map[string]Service{"dev": a}, map[string]Service{"dev": b})[0]
	if got, want := c.Summary(), "~ dev  1 (9f8e7d6) -> 2 (9f8e7d6), params.replicas, secrets: db_password 3 -> 4, secrets: -gone, secrets: +new"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestDiffNilParams(t *testing.T) {
	a, b := svc("1"), svc("1")
	a.Params, b.Params = nil, map[string]any{"x": json.Number("1")}
	if c := Diff(map[string]Service{"s": a}, map[string]Service{"s": b})[0]; !reflect.DeepEqual(c.Fields, []string{"params.x"}) {
		t.Fatalf("%v", c.Fields)
	}
}

func TestDiffParamsByText(t *testing.T) {
	a, b := svc("1"), svc("1")
	a.Params = map[string]any{"v": json.Number("3"), "nested": map[string]any{"x": json.Number("1")}}
	b.Params = map[string]any{"v": json.Number("3.0"), "nested": map[string]any{"x": json.Number("1")}}
	got := changedFields(a, b)
	if !reflect.DeepEqual(got, []string{"params.v"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSummaryShowsTheMark(t *testing.T) {
	from, to := svc("14"), svc("16")
	to.Artifact.Revision, to.Artifact.Modified = "a1b2c3d4e5f6", true
	c := Diff(map[string]Service{"api": from}, map[string]Service{"api": to})[0]
	if got, want := c.Summary(), "~ api  14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestSummaryOfKept(t *testing.T) {
	kept := func(s Service, keep int, versions ...string) Service {
		s.KeepVersions, s.Kept = keep, []Kept{}
		for _, v := range versions {
			s.Kept = append(s.Kept, Kept{Version: v})
		}
		return s
	}
	from, to := svc("7"), svc("8")
	from.Artifact.Revision, to.Artifact.Revision = "1a2b3c4d5e", "9f8e7d6c5b"
	cases := []struct {
		from, to Service
		fields   []string
		want     string
	}{
		{kept(from, 2, "6", "5"), kept(to, 2, "7", "6"), []string{"kept", "version"}, "~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)"},
		{kept(to, 2, "7"), kept(to, 2), []string{"kept"}, "~ dev-static  kept none (was 7)"},
		{kept(to, 2, "7", "6"), kept(to, 1, "7"), []string{"keep_versions", "kept"}, "~ dev-static  keep_versions 1 (was 2), kept 7 (was 7, 6)"},
	}
	for _, tc := range cases {
		c := Diff(map[string]Service{"dev-static": tc.from}, map[string]Service{"dev-static": tc.to})[0]
		if !reflect.DeepEqual(c.Fields, tc.fields) {
			t.Errorf("fields %v, want %v", c.Fields, tc.fields)
		}
		if got := c.Summary(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}
