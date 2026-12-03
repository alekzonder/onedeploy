package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestTargetSources(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	f.release(t, "2")
	f.revision(t, stateDoc("prod", "7", 0))

	p := f.build(t, Source{Kind: "latest"})
	if p.Source != "release 2" || p.Target.Services["web"].Artifact.Version != "2" {
		t.Errorf("latest: source %q, target %+v", p.Source, p.Target.Services)
	}
	if p.Target.Source != "release 2" || p.Target.Revision != 0 || p.BaseRevision != 1 {
		t.Errorf("latest: target source %q revision %d, base %d", p.Target.Source, p.Target.Revision, p.BaseRevision)
	}
	if p.Status != "ready" || p.By != "alice" || p.ID == 0 || !p.Created.Equal(testNow) {
		t.Errorf("latest: status %q by %q id %d created %v", p.Status, p.By, p.ID, p.Created)
	}

	p = f.build(t, Source{Kind: "release", Release: 1})
	if p.Source != "release 1" || p.Target.Services["web"].Artifact.Version != "1" {
		t.Errorf("release 1: source %q, target %+v", p.Source, p.Target.Services)
	}

	p = f.build(t, Source{Kind: "revision", Revision: 1})
	if p.Source != "rollback to 1" || p.Target.Source != "rollback to 1" || p.Target.Revision != 0 ||
		p.Target.Services["web"].Artifact.Version != "7" {
		t.Errorf("revision: source %q, target %+v", p.Source, p.Target)
	}

	p = f.build(t, fileSource(stateDoc("prod", "9", 1)))
	if p.Source != "manual" || p.Target.Source != "manual" || p.Target.Revision != 0 ||
		p.Target.Services["web"].Artifact.Version != "9" {
		t.Errorf("file: source %q, target %+v", p.Source, p.Target)
	}

}

func TestRetryOfAFailedPlan(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	f.release(t, "2")
	f.build(t, Source{Kind: "latest"})

	// The newest plan is ready: nothing to retry.
	_, err := f.p.Build(context.Background(), "shop", "prod", Source{Kind: "retry"}, "alice")
	if err == nil || err.Error() != "nothing to retry: the last plan of shop/prod did not fail" || !errors.Is(err, ErrCannotPlan) {
		t.Errorf("retry after a ready plan: %v", err)
	}

	f.setOffline("a")
	failed := f.build(t, Source{Kind: "release", Release: 1})
	if failed.Status != "failed" {
		t.Fatalf("plan with an offline agent: %q", failed.Status)
	}
	p := f.build(t, Source{Kind: "retry"})
	if p.Source != "release 1" || p.Target.Services["web"].Artifact.Version != "1" || p.ID == failed.ID {
		t.Errorf("retry: source %q, target %+v", p.Source, p.Target.Services)
	}
}

func TestRetryWithoutAPlan(t *testing.T) {
	f := newFixture(t)
	_, err := f.p.Build(context.Background(), "shop", "prod", Source{Kind: "retry"}, "alice")
	if err == nil || err.Error() != "no plan of shop/prod yet" || !errors.Is(err, ErrCannotPlan) {
		t.Errorf("retry with no plan: %v", err)
	}
}

func TestSourceErrors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	cases := []struct {
		src  Source
		want string
		kind error
	}{
		{Source{Kind: "latest"}, "product shop has no release", ErrCannotPlan},
		{Source{Kind: "release", Release: 5}, "release 5 of shop does not exist", ErrNotFound},
		{Source{Kind: "revision", Revision: 3}, "revision 3 of shop/prod does not exist", ErrNotFound},
		{Source{Kind: "bogus"}, `unknown source "bogus"`, ErrCannotPlan},
		{fileSource("format: 1\nproduct: shop\n"), "state: ", ErrCannotPlan},
	}
	for _, c := range cases {
		_, err := f.p.Build(ctx, "shop", "prod", c.src, "alice")
		if err == nil || !strings.HasPrefix(err.Error(), c.want) || !errors.Is(err, c.kind) {
			t.Errorf("%+v: %v, want %q (%v)", c.src, err, c.want, c.kind)
		}
	}
	if plans, _ := f.st.Plans("shop", "prod", 0); len(plans) != 0 {
		t.Errorf("an error stored %d plans", len(plans))
	}
}

func TestUnknownPair(t *testing.T) {
	f := newFixture(t)
	f.release(t, "1")
	for _, pair := range [][2]string{{"shop", "staging"}, {"other", "prod"}} {
		_, err := f.p.Build(context.Background(), pair[0], pair[1], Source{Kind: "latest"}, "alice")
		want := pair[0] + "/" + pair[1] + " is not configured on this master"
		if err == nil || err.Error() != want || !errors.Is(err, ErrNotFound) {
			t.Errorf("%v: %v, want %q", pair, err, want)
		}
	}
}

func TestRejectedReleaseCannotBePlanned(t *testing.T) {
	f := newFixture(t)
	row, _, err := f.st.AddRejectedRelease("shop", "spec: no services", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.p.Build(context.Background(), "shop", "prod", Source{Kind: "release", Release: row.Number}, "alice")
	if err == nil || err.Error() != "release 1 of shop was rejected: spec: no services" || !errors.Is(err, ErrCannotPlan) {
		t.Errorf("rejected release: %v", err)
	}
}

func TestPlanFromFileWrongEnvironment(t *testing.T) {
	f := newFixture(t)
	_, err := f.p.Build(context.Background(), "shop", "prod", fileSource(stateDoc("test", "1", 0)), "alice")
	if err == nil || err.Error() != "the file is for shop/test, the plan is for shop/prod" || !errors.Is(err, ErrCannotPlan) {
		t.Errorf("wrong environment: %v", err)
	}
}

func TestPlanFromFileWarnsWhenOutdated(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.revision(t, stateDoc("prod", "1", 0))
	f.revision(t, stateDoc("prod", "2", 0))
	f.revision(t, stateDoc("prod", "3", 0))

	p := f.build(t, fileSource(stateDoc("prod", "5", 1)))
	want := []string{"the file was exported from revision 1, the environment is at 3; changed since: ~ web  1 -> 3"}
	if !slices.Equal(p.Warnings, want) || p.BaseRevision != 3 {
		t.Errorf("warnings %q, base %d", p.Warnings, p.BaseRevision)
	}

	p = f.build(t, fileSource(stateDoc("prod", "5", 3)))
	if len(p.Warnings) != 0 {
		t.Errorf("a file of the desired revision: warnings %q", p.Warnings)
	}

	p = f.build(t, fileSource(stateDoc("prod", "5", 9)))
	want = []string{"the file names revision 9, which this master does not have"}
	if !slices.Equal(p.Warnings, want) {
		t.Errorf("unknown revision: warnings %q", p.Warnings)
	}
}

func TestReleaseWarnsAboutUnconfiguredEnvironments(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	p := f.build(t, Source{Kind: "latest"})
	want := []string{`environment "staging" of the product file is not configured on this master`}
	if !slices.Equal(p.Warnings, want) {
		t.Errorf("warnings %q", p.Warnings)
	}
}

func TestBuildConcurrently(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	done := make(chan error, 8)
	for i := range 8 {
		env := "prod"
		if i%2 == 1 {
			env = "test"
		}
		go func() {
			_, err := f.p.Build(context.Background(), "shop", env, Source{Kind: "latest"}, "alice")
			done <- err
		}()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	plans, err := f.st.Plans("shop", "", 0)
	if err != nil || len(plans) != 8 {
		t.Errorf("%d plans, %v", len(plans), err)
	}
	for _, p := range plans {
		if p.Environment == "prod" && p.Status != "ready" {
			t.Errorf("plan %d: %s %+v", p.ID, p.Status, p.Checks)
		}
	}
}

func TestPinsApplyToReleaseSources(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.release(t, "1")
	f.release(t, "2")
	if err := f.st.SetPin("shop", "prod", "web", "7", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetPin("shop", "prod", "gone", "3", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetPin("shop", "test", "web", "9", "alice"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"pin of service gone (version 3) matches no service of release %d in prod",
		"service web: pinned to version 7",
	}
	for _, c := range []struct {
		src    Source
		number int
	}{{Source{Kind: "latest"}, 2}, {Source{Kind: "release", Release: 1}, 1}} {
		p := f.build(t, c.src)
		web := p.Target.Services["web"]
		if web.Artifact.Version != "7" || web.Artifact.Revision != "" || web.Artifact.Ref != "img/web" {
			t.Errorf("%s: web %+v", c.src.Kind, web.Artifact)
		}
		for _, w := range []string{fmt.Sprintf(want[0], c.number), want[1]} {
			if !slices.Contains(p.Warnings, w) {
				t.Errorf("%s: no warning %q in %q", c.src.Kind, w, p.Warnings)
			}
		}
	}
	// A state file names exact versions: pins do not apply.
	p := f.build(t, fileSource(stateDoc("prod", "9", 0)))
	if v := p.Target.Services["web"].Artifact.Version; v != "9" || slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, "pin") }) {
		t.Errorf("file: version %s, warnings %q", v, p.Warnings)
	}
}
