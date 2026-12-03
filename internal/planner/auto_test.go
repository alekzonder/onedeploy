package planner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alekzonder/onedeploy/internal/server/config"
)

// after makes shop/prod come after shop/test.
func (f *fixture) after(t *testing.T) {
	t.Helper()
	p := f.cfg.Products["shop"]
	envs := map[string]config.Environment{}
	for name, e := range p.Environments {
		envs[name] = e
	}
	e := envs["prod"]
	e.After = "test"
	envs["prod"] = e
	p.Environments = envs
	f.cfg.Products["shop"] = p
}

func TestPrepareStoresNothingSaveStores(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	p, err := f.p.Prepare(context.Background(), "shop", "prod", Source{Kind: SourceAuto}, "automation")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != 0 || p.Status != StatusReady || !p.Auto || p.Source != "release 1" || p.By != "automation" {
		t.Fatalf("%+v", p)
	}
	if plans, _ := f.st.Plans("shop", "prod", 0); len(plans) != 0 {
		t.Fatalf("Prepare stored %d plans", len(plans))
	}
	if err := f.p.Save(p); err != nil {
		t.Fatal(err)
	}
	if got, err := f.st.Plan(p.ID); err != nil || p.ID == 0 || !got.Auto || got.Source != "release 1" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestAutoSourceIsTheLatestReleaseWithPins(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	f.release(t, "2")
	if err := f.st.SetPin("shop", "prod", "web", "7", "alice"); err != nil {
		t.Fatal(err)
	}
	p := f.build(t, Source{Kind: SourceAuto})
	if p.Source != "release 2" || !p.Auto || p.Target.Services["web"].Artifact.Version != "7" {
		t.Errorf("%+v", p)
	}
	if n, err := f.p.Eligible("shop", "prod"); err != nil || n != 2 {
		t.Errorf("eligible %d %v", n, err)
	}
	latest := f.build(t, Source{Kind: SourceLatest})
	if latest.Auto {
		t.Errorf("a plan of source latest is not automation's: %+v", latest)
	}
}

func TestAutoSourceWithoutARelease(t *testing.T) {
	f := newFixture(t)
	_, err := f.p.Prepare(context.Background(), "shop", "prod", Source{Kind: SourceAuto}, "alice")
	if !errors.Is(err, ErrCannotPlan) || err.Error() != "no eligible release" {
		t.Errorf("err=%v", err)
	}
	f.after(t)
	f.release(t, "1")
	_, err = f.p.Prepare(context.Background(), "shop", "prod", Source{Kind: SourceAuto}, "alice")
	if !errors.Is(err, ErrCannotPlan) || err.Error() != "no release has been verified on test yet" {
		t.Errorf("err=%v", err)
	}
}

func TestAutoSourceAfterTakesTheVerifiedRelease(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.after(t)
	f.release(t, "1")
	f.release(t, "2")
	if err := f.st.SetVerifiedRelease("shop", "test", 1); err != nil {
		t.Fatal(err)
	}
	if n, err := f.p.Eligible("shop", "prod"); err != nil || n != 1 {
		t.Errorf("eligible %d %v", n, err)
	}
	p := f.build(t, Source{Kind: SourceAuto})
	if p.Source != "release 1" || p.Target.Services["web"].Artifact.Version != "1" {
		t.Errorf("%+v", p)
	}
}

// TestUnverifiedWarningOfThePlanner: for an environment with after, a
// service whose target version is not what the after environment's
// desired revision has is warned about, on every source that takes its
// target from a release or a file.
func TestUnverifiedWarningOfThePlanner(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.after(t)
	f.release(t, "14")
	none := "service web: version 14 is not what test runs now (test does not run web)"
	if p := f.build(t, Source{Kind: SourceRelease, Release: 1}); !slices.Contains(p.Warnings, none) {
		t.Errorf("no desired revision on test: %q", p.Warnings)
	}
	if _, err := f.st.AddRevision(parseState(t, stateDoc("test", "12", 0)), "manual", "x", 0); err != nil {
		t.Fatal(err)
	}
	has := "service web: version 14 is not what test runs now (test runs 12)"
	for _, src := range []Source{{Kind: SourceLatest}, {Kind: SourceRelease, Release: 1}} {
		if p := f.build(t, src); !slices.Contains(p.Warnings, has) {
			t.Errorf("source %s: %q", src.Kind, p.Warnings)
		}
	}
	if p := f.build(t, fileSource(stateDoc("prod", "14", 0))); !slices.Contains(p.Warnings, has) {
		t.Errorf("source file: %q", p.Warnings)
	}
	if p := f.build(t, fileSource(stateDoc("prod", "12", 0))); len(p.Warnings) != 0 {
		t.Errorf("the version test has: %q", p.Warnings)
	}
}

func TestReleaseOf(t *testing.T) {
	for source, want := range map[string]int{"release 14": 14, "release 1": 1, "release 0": 0, "release 01": 0,
		"manual": 0, "rollback to 3": 0, "release x": 0, "": 0} {
		n, ok := ReleaseOf(source)
		if n != want || ok != (want > 0) {
			t.Errorf("%q: %d %v", source, n, ok)
		}
	}
	if ReleaseSource(14) != "release 14" {
		t.Error(ReleaseSource(14))
	}
}
