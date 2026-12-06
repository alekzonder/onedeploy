package planner

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

// keptVersions are the versions of a kept list, space separated.
func keptVersions(kept []state.Kept) string {
	var out []string
	for _, k := range kept {
		out = append(out, k.Version)
	}
	return strings.Join(out, " ")
}

func TestKeptOfTheDesignExamples(t *testing.T) {
	svc := func(ref, version string, keep int, kept ...string) *state.Service {
		s := &state.Service{Module: "fake", Artifact: state.Artifact{Ref: ref, Version: version, Revision: "r" + version},
			KeepVersions: keep}
		for _, v := range kept {
			s.Kept = append(s.Kept, state.Kept{Version: v, Revision: "r" + v})
		}
		return s
	}
	all := func(string) bool { return true }
	for _, c := range []struct {
		name         string
		base, target *state.Service
		released     func(string) bool
		want         string // the versions, space separated
	}{
		{"no revision", nil, svc("img", "8", 2), all, ""},
		{"a new version", svc("img", "7", 2, "6", "5"), svc("img", "8", 2), all, "7 6"},
		{"params changed", svc("img", "8", 2, "7", "6"), svc("img", "8", 2), all, "7 6"},
		{"rollback", svc("img", "8", 2, "7", "6"), svc("img", "7", 2), all, "8 6"},
		{"keep_versions lowered", svc("img", "8", 2, "7", "6"), svc("img", "9", 1), all, "8"},
		{"keep_versions 0", svc("img", "8", 2, "7", "6"), svc("img", "9", 0), all, ""},
		{"never released", svc("img", "8", 2, "7", "6"), svc("img", "9", 2), func(v string) bool { return v != "8" }, "7 6"},
		{"the base was plain", svc("img", "8", 0), svc("img", "9", 2), all, ""},
		{"another ref", svc("other", "8", 2, "7"), svc("img", "9", 2), all, ""},
	} {
		if got := keptVersions(keptOf(*c.target, c.base, c.released)); got != c.want {
			t.Errorf("%s: kept %q, want %q", c.name, got, c.want)
		}
	}

	base := svc("img", "7", 2, "6", "5")
	base.Artifact.Modified = true
	base.Kept[0].Modified = true
	got := keptOf(*svc("img", "8", 2), base, all)
	want := []state.Kept{{Version: "7", Revision: "r7", Modified: true}, {Version: "6", Revision: "r6", Modified: true}}
	if !slices.Equal(got, want) {
		t.Errorf("a new version: kept %+v, want %+v", got, want)
	}
}

func TestReleaseTargetGetsKept(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	desired := keepState("7", 2, `[{version: "6"}, {version: "5"}]`)
	f.revision(t, desired)
	f.runs(t, "a", desired)
	n := f.keepRelease(t, "8", 2)
	p := f.build(t, Source{Kind: SourceRelease, Release: n})
	if got := keptVersions(p.Target.Services["static"].Kept); got != "7 6" {
		t.Errorf("kept %q, want 7 6", got)
	}
	if got, want := describeActions(p), "a/static@8:create[] a/static@7:none[] a/static@6:none[] a/static@5:remove[]"; got != want {
		t.Errorf("actions\n got %s\nwant %s", got, want)
	}

	// The release of static@7 never succeeded: no agent reports it.
	f.runs(t, "a", keepState("6", 1, `[{version: "5"}]`))
	p = f.build(t, Source{Kind: SourceRelease, Release: n})
	if got := keptVersions(p.Target.Services["static"].Kept); got != "6 5" {
		t.Errorf("without static@7: kept %q, want 6 5", got)
	}
	for _, a := range p.Actions {
		if a.Slot == "7" {
			t.Errorf("an action for static@7: %+v", a)
		}
	}
}

func TestRevisionSourceIgnoresItsOwnKept(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	first := f.revision(t, keepState("7", 2, `[{version: "6"}]`))
	desired := keepState("8", 2, `[{version: "7"}, {version: "6"}]`)
	f.revision(t, desired)
	f.runs(t, "a", desired)
	p := f.build(t, Source{Kind: SourceRevision, Revision: first})
	svc := p.Target.Services["static"]
	if svc.Artifact.Version != "7" || keptVersions(svc.Kept) != "8 6" {
		t.Errorf("target %s, kept %q; want 7, kept 8 6", svc.Artifact.Version, keptVersions(svc.Kept))
	}
}

func TestFileKeptIsUsedAsWritten(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	desired := keepState("8", 2, `[{version: "7"}, {version: "6"}]`)
	f.revision(t, desired)
	f.runs(t, "a", desired)

	p := f.build(t, fileSource(keepState("8", 2, "[]")))
	if got := keptVersions(p.Target.Services["static"].Kept); got != "" {
		t.Errorf("kept: []: kept %q", got)
	}
	if got, want := describeActions(p), "a/static@8:none[] a/static@6:remove[] a/static@7:remove[]"; got != want {
		t.Errorf("kept: []: actions\n got %s\nwant %s", got, want)
	}

	// kept: with no value is the empty list too, not the absent key.
	p = f.build(t, fileSource(keepState("8", 2, "")+"    kept:\n"))
	if p == nil {
		t.Fatal("kept: with no value: nothing to change")
	}
	if got := keptVersions(p.Target.Services["static"].Kept); got != "" {
		t.Errorf("kept: with no value: kept %q", got)
	}
	if got, want := describeActions(p), "a/static@8:none[] a/static@6:remove[] a/static@7:remove[]"; got != want {
		t.Errorf("kept: with no value: actions\n got %s\nwant %s", got, want)
	}

	// Without the key kept is computed (the params change so that there
	// is a plan to look at).
	p = f.build(t, fileSource(strings.Replace(keepState("8", 2, ""), "port: 80", "port: 81", 1)))
	if got := keptVersions(p.Target.Services["static"].Kept); got != "7 6" {
		t.Errorf("no key: kept %q, want 7 6", got)
	}

	p = f.build(t, fileSource(keepState("8", 2, `[{version: "4"}]`)))
	if got := keptVersions(p.Target.Services["static"].Kept); got != "4" {
		t.Errorf("kept 4: kept %q", got)
	}
	if got, want := describeActions(p), "a/static@8:none[] a/static@4:create[] a/static@6:remove[] a/static@7:remove[]"; got != want {
		t.Errorf("kept 4: actions\n got %s\nwant %s", got, want)
	}
}

func TestFileKeptWithoutTheRunningVersionWarns(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	desired := keepState("8", 2, `[{version: "7"}, {version: "6"}]`)
	f.revision(t, desired)
	f.runs(t, "a", desired)

	// The exported file with the version changed by hand.
	p := f.build(t, fileSource(keepState("9", 2, `[{version: "7"}, {version: "6"}]`)))
	want := []string{"service static: version 8 runs now and is not in kept: its slot is removed; delete the key kept to have the list computed"}
	if !slices.Equal(p.Warnings, want) {
		t.Errorf("warnings %q, want %q", p.Warnings, want)
	}
	if p.Status != StatusReady {
		t.Errorf("status %q", p.Status)
	}
	if got, want := describeActions(p), "a/static@9:create[] a/static@7:none[] a/static@6:none[] a/static@8:remove[]"; got != want {
		t.Errorf("actions\n got %s\nwant %s", got, want)
	}

	// Without the key kept is computed: 8 is kept, no warning.
	p = f.build(t, fileSource(keepState("9", 2, "")))
	if len(p.Warnings) != 0 {
		t.Errorf("no key: warnings %q", p.Warnings)
	}
	if got := keptVersions(p.Target.Services["static"].Kept); got != "8 7" {
		t.Errorf("no key: kept %q, want 8 7", got)
	}

	// The version unchanged: what the file keeps is no surprise.
	p = f.build(t, fileSource(keepState("8", 2, `[{version: "7"}]`)))
	if len(p.Warnings) != 0 {
		t.Errorf("same version: warnings %q", p.Warnings)
	}

	// Another image: a computed list would not keep 8 either, so the hint
	// would be wrong and there is no warning.
	other := strings.Replace(keepState("9", 2, `[{version: "7"}]`), "ref: img/web", "ref: img/other", 1)
	p = f.build(t, fileSource(other))
	if len(p.Warnings) != 0 {
		t.Errorf("another ref: warnings %q", p.Warnings)
	}
}

func TestKeptCountsOnlyTheAgentsOfThePlan(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	f.agent(t, "off", nil, slotModule())
	f.revision(t, keepState("8", 2, `[{version: "7"}]`))
	f.runs(t, "a", keepState("8", 1, ""))
	f.runs(t, "off", keepState("8", 2, `[{version: "7"}]`))
	if err := f.st.SetAgentDisabled("off", true); err != nil {
		t.Fatal(err)
	}
	n := f.keepRelease(t, "9", 2)
	p := f.build(t, Source{Kind: SourceRelease, Release: n})
	if got := keptVersions(p.Target.Services["static"].Kept); got != "8" {
		t.Errorf("kept %q, want 8: only the disabled agent has 7", got)
	}
}

func TestKeptWithUnknownStatusIsNotDropped(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	desired := keepState("8", 2, `[{version: "7"}, {version: "6"}]`)
	f.revision(t, desired)
	f.runs(t, "a", desired)
	f.run.set("a", "static@6", "check", missing())
	f.run.set("a", "static@6", "status", api.TaskResult{Error: "docker is not running"})
	p := f.build(t, fileSource(strings.Replace(keepState("8", 2, ""), "port: 80", "port: 81", 1)))
	if got := keptVersions(p.Target.Services["static"].Kept); got != "7 6" {
		t.Errorf("kept %q, want 7 6", got)
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
	if p.Status != StatusFailed {
		t.Errorf("status %q, want failed", p.Status)
	}
	for _, a := range p.Actions {
		if a.Slot == "6" && a.Action == state.Remove {
			t.Errorf("static@6 is removed: %+v", a)
		}
	}
	wantCheck(t, p, "state", "service static@6 on a: status: docker is not running")
	wantCheck(t, p, "artifact")
}

func TestTheDesiredRevisionPlannedAgainIsNothingToChange(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	before := keepState("7", 2, `[{version: "6"}]`)
	f.revision(t, before)
	f.runs(t, "a", before)
	n := f.keepRelease(t, "8", 2)
	p := f.build(t, Source{Kind: SourceRelease, Release: n})
	if _, err := f.st.AddRevision(p.Target, p.Source, "test", 0); err != nil {
		t.Fatal(err)
	}
	doc, err := p.Target.YAML()
	if err != nil {
		t.Fatal(err)
	}
	f.runs(t, "a", string(doc))
	if got := keptVersions(p.Target.Services["static"].Kept); got != "7 6" {
		t.Fatalf("kept %q, want 7 6", got)
	}
	if again := f.build(t, Source{Kind: SourceRelease, Release: n}); again != nil {
		t.Errorf("plan %s, want nothing to change", describeActions(again))
	}
}

func missing() api.TaskResult {
	return api.TaskResult{OK: true, Check: &module.CheckResponse{Missing: true}}
}

func TestKeptVersionGoneFromTheRegistry(t *testing.T) {
	desired := keepState("8", 2, `[{version: "7"}, {version: "6"}]`)
	setup := func(t *testing.T) *fixture {
		f := newFixture(t)
		f.agent(t, "a", nil, slotModule())
		f.agent(t, "b", nil, slotModule())
		f.revision(t, desired)
		f.runs(t, "a", desired)
		f.run.set("a", "static@6", "check", missing())
		f.run.set("b", "static@6", "check", missing())
		return f
	}
	f := setup(t)
	p := f.build(t, fileSource(keepState("8", 2, "")))
	if want := []string{"service static: kept version 6 is gone from the registry and is not kept"}; !slices.Equal(p.Warnings, want) {
		t.Errorf("warnings %q, want %q", p.Warnings, want)
	}
	wantCheck(t, p, "artifact")
	if got := keptVersions(p.Target.Services["static"].Kept); got != "7" {
		t.Errorf("kept %q, want 7", got)
	}
	want := "a/static@8:none[] a/static@7:none[] a/static@6:remove[] b/static@8:create[] b/static@7:create[]"
	if got := describeActions(p); got != want {
		t.Errorf("actions\n got %s\nwant %s", got, want)
	}

	// Converged everywhere: the answer is ignored, nothing to change.
	f = setup(t)
	f.runs(t, "b", desired)
	if p := f.build(t, fileSource(keepState("8", 2, ""))); p != nil {
		t.Errorf("plan %s %q, want nothing to change", describeActions(p), p.Warnings)
	}

	// A check that fails otherwise fails the artifact check as before.
	f = setup(t)
	f.run.set("b", "static@6", "check", api.TaskResult{Error: "registry unreachable"})
	p = f.build(t, fileSource(keepState("8", 2, "")))
	wantCheck(t, p, "artifact", "service static@6 on b: registry unreachable")

	// Missing for the current version fails the artifact check as before.
	f = setup(t)
	f.run.set("b", "static@8", "check", missing())
	p = f.build(t, fileSource(keepState("8", 2, "")))
	wantCheck(t, p, "artifact", "service static@8 on b: the artifact img/web:8 does not exist")
}

func TestComputedKeptThatSharesASlotFailsTheStateCheck(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	desired := keepState("1.2", 1, "")
	f.revision(t, desired)
	f.runs(t, "a", desired)
	slot := state.SlotName("1.2")
	n := f.keepRelease(t, slot, 1)
	before := len(f.run.callsOf("a"))
	p := f.build(t, Source{Kind: SourceRelease, Release: n})
	if got := keptVersions(p.Target.Services["static"].Kept); got != "1.2" {
		t.Errorf("kept %q, want 1.2", got)
	}
	wantCheck(t, p, "state", fmt.Sprintf(`service static: versions %q and "1.2" share the slot %q`, slot, slot))
	if p.Status != StatusFailed {
		t.Errorf("status %q", p.Status)
	}
	if calls := f.run.callsOf("a")[before:]; len(calls) != 0 {
		t.Errorf("tasks were run: %+v", calls)
	}
}
