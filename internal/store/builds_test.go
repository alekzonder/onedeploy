package store

import (
	"reflect"
	"testing"
	"time"
)

func oc(build, status string, done bool) BuildOutcome {
	return BuildOutcome{Build: build, Status: status, Done: done}
}

// names lists the builds with their status, ignoring the times.
func names(t *testing.T, s *Store, product string) map[string]string {
	t.Helper()
	got, err := s.BuildOutcomes(product)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, o := range got {
		m[o.Build] = o.Status
	}
	return m
}

func TestRecordBuildReport(t *testing.T) {
	s, _ := openTemp(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return t0 }

	changed, err := s.RecordBuildReport("shop", BuildReport{Digest: "d1", Received: t0, Revision: "r1", Subject: "one", Clean: true, Complete: true},
		[]BuildOutcome{oc("web", "built", true), oc("api", "failed", false)})
	if err != nil || !changed {
		t.Fatalf("first: %v %v", changed, err)
	}
	// A partial report updates only the builds it names.
	t1 := t0.Add(time.Hour)
	if changed, err = s.RecordBuildReport("shop", BuildReport{Digest: "d2", Received: t1, Revision: "r2", Clean: true},
		[]BuildOutcome{oc("api", "built", true)}); err != nil || !changed {
		t.Fatalf("partial: %v %v", changed, err)
	}
	got, err := s.BuildOutcomes("shop")
	want := []BuildOutcome{
		{Build: "api", Status: "built", Done: true, Revision: "r2", Reported: t1},
		{Build: "web", Status: "built", Done: true, Revision: "r1", Reported: t0},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("after partial: %+v %v\nwant %+v", got, err, want)
	}
	// A complete report drops the builds it does not name.
	if _, err = s.RecordBuildReport("shop", BuildReport{Digest: "d3", Received: t1, Revision: "r3", Clean: true, Complete: true},
		[]BuildOutcome{oc("web", "skipped", true)}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "shop"); !reflect.DeepEqual(got, map[string]string{"web": "skipped"}) {
		t.Fatalf("after complete: %v", got)
	}
	// A report with builds_error leaves the outcomes, even a complete one,
	// and is stored as not clean.
	if _, err = s.RecordBuildReport("shop", BuildReport{Digest: "d4", Received: t1, Revision: "r4", Clean: true, Complete: true, BuildsError: "cannot list"},
		nil); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "shop"); !reflect.DeepEqual(got, map[string]string{"web": "skipped"}) {
		t.Fatalf("after builds_error: %v", got)
	}
	rep, err := s.LastBuildReport("shop")
	if err != nil || rep == nil || rep.Clean || rep.BuildsError != "cannot list" || rep.Digest != "d4" || rep.Used || !rep.Complete || !rep.Received.Equal(t1) {
		t.Fatalf("report: %+v %v", rep, err)
	}
}

func TestLastBuildReportNone(t *testing.T) {
	s, _ := openTemp(t)
	if rep, err := s.LastBuildReport("shop"); err != nil || rep != nil {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestSameReportTwiceChangesNothing(t *testing.T) {
	s, _ := openTemp(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	rep := BuildReport{Digest: "d1", Received: t0, Revision: "r1", Subject: "s", Clean: true}
	if changed, err := s.RecordBuildReport("shop", rep, []BuildOutcome{oc("web", "built", true)}); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if err := s.UseBuildReport("shop", "d1"); err != nil {
		t.Fatal(err)
	}
	rep.Received = t0.Add(time.Hour)
	if changed, err := s.RecordBuildReport("shop", rep, []BuildOutcome{oc("web", "failed", false)}); err != nil || changed {
		t.Fatalf("again: %v %v", changed, err)
	}
	got, err := s.LastBuildReport("shop")
	if err != nil || got == nil || !got.Used || !got.Received.Equal(t0) {
		t.Fatalf("%+v %v", got, err)
	}
	if got := names(t, s, "shop"); got["web"] != "built" {
		t.Fatalf("outcomes changed: %v", got)
	}
}

func TestNewReportResetsUsed(t *testing.T) {
	s, _ := openTemp(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, err := s.RecordBuildReport("shop", BuildReport{Digest: "d1", Received: t0}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UseBuildReport("shop", "d1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordBuildReport("shop", BuildReport{Digest: "d2", Received: t0}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastBuildReport("shop"); err != nil || got.Used || got.Digest != "d2" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestUseBuildReportOnlyTheStoredOne(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.RecordBuildReport("shop", BuildReport{Digest: "d1", Received: time.Now().UTC()}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UseBuildReport("shop", "other"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastBuildReport("shop"); err != nil || got.Used {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.UseBuildReport("shop", "d1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastBuildReport("shop"); err != nil || !got.Used {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestBuildOutcomesSorted(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.RecordBuildReport("shop", BuildReport{Digest: "d1", Received: time.Now().UTC()},
		[]BuildOutcome{oc("web", "built", true), oc("api", "built", true), oc("db", "blocked", false)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.BuildOutcomes("shop")
	if err != nil || len(got) != 3 || got[0].Build != "api" || got[1].Build != "db" || got[2].Build != "web" || got[1].Done {
		t.Fatalf("%+v %v", got, err)
	}
	if none, err := s.BuildOutcomes("nosuch"); err != nil || len(none) != 0 {
		t.Fatalf("%+v %v", none, err)
	}
}

func TestBuildsArePerProduct(t *testing.T) {
	s, _ := openTemp(t)
	now := time.Now().UTC()
	for _, p := range []string{"shop", "blog"} {
		if _, err := s.RecordBuildReport(p, BuildReport{Digest: "d-" + p, Received: now, Complete: true},
			[]BuildOutcome{oc("web", "built", true)}); err != nil {
			t.Fatal(err)
		}
	}
	// A complete report of one product drops nothing of the other.
	if _, err := s.RecordBuildReport("shop", BuildReport{Digest: "d2", Received: now, Complete: true}, nil); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "shop"); len(got) != 0 {
		t.Errorf("shop: %v", got)
	}
	if got := names(t, s, "blog"); got["web"] != "built" {
		t.Errorf("blog: %v", got)
	}
	if rep, err := s.LastBuildReport("blog"); err != nil || rep.Digest != "d-blog" {
		t.Errorf("blog report: %+v %v", rep, err)
	}
}
