package planner

import (
	"fmt"
	"maps"
	"slices"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// keptOf is the kept list of a target service by the rule of the design. base is the same service in the
// desired revision (nil when there is none); released reports whether an agent recorded a successful
// release of the slot of that version.
//
// The candidates are the base's version, then its kept, in order; a
// candidate stays when released says so; the list is the first
// KeepVersions of those left, without the target's version and without
// repeats. The base counts only when it has the target's artifact ref
// and keep_versions; a target without keep_versions keeps nothing (nil).
func keptOf(target state.Service, base *state.Service, released func(version string) bool) []state.Kept {
	if target.KeepVersions == 0 {
		return nil
	}
	out := []state.Kept{}
	if base == nil || base.Artifact.Ref != target.Artifact.Ref || base.KeepVersions == 0 {
		return out
	}
	a := base.Artifact
	candidates := append([]state.Kept{{Version: a.Version, Digest: a.Digest, Revision: a.Revision, Modified: a.Modified}}, base.Kept...)
	for _, c := range candidates {
		if len(out) == target.KeepVersions {
			break
		}
		taken := func(k state.Kept) bool { return k.Version == c.Version }
		if c.Version == target.Artifact.Version || slices.ContainsFunc(out, taken) || !released(c.Version) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// keep sets Kept of every service of the target: for kinds auto, latest, release and revision always by keptOf
// (what the source wrote is dropped); for file by keptOf only where Kept is nil; for retry nothing. Only
// the reports of the agents count. It returns the warnings of a file's kept that leaves out the version
// that runs now.
func (p *Planner) keep(t *target, kind string, desired *store.RevisionRow, reports map[string][]api.ServiceStatus,
	agents []api.Agent) []string {
	if kind == SourceRetry {
		return nil
	}
	ours := make(map[string][]api.ServiceStatus, len(agents))
	for _, a := range agents {
		ours[a.Name] = reports[a.Name]
	}
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(t.state.Services)) {
		svc := t.state.Services[name]
		var base *state.Service
		if desired != nil {
			if b, ok := desired.State.Services[name]; ok {
				base = &b
			}
		}
		released := func(version string) bool { return releasedSlot(ours, name, version) }
		if kind == SourceFile && svc.Kept != nil {
			if runningNotKept(svc, base, released) {
				warnings = append(warnings, fmt.Sprintf("service %s: version %s runs now and is not in kept: "+
					"its slot is removed; delete the key kept to have the list computed", name, base.Artifact.Version))
			}
			continue
		}
		svc.Kept = keptOf(svc, base, released)
		if t.state.VerifiedRelease != 0 && desired != nil && desired.State.VerifiedRelease == 0 {
			for i := range svc.Kept {
				svc.Kept[i].Digest = ""
			}
		}
		t.state.Services[name] = svc
	}
	return warnings
}

// runningNotKept reports whether a service of a file, with its kept as
// written, changes the version and leaves out the version of the desired
// revision, which had keep_versions and whose slot was released: the slot
// of the version that runs now would be removed. A file that changes the
// image too is not one: a computed list would not keep that version
// either (see keptOf).
func runningNotKept(svc state.Service, base *state.Service, released func(version string) bool) bool {
	if svc.KeepVersions == 0 || base == nil || base.KeepVersions == 0 || base.Artifact.Ref != svc.Artifact.Ref {
		return false
	}
	v := base.Artifact.Version
	return svc.Artifact.Version != v && !slices.Contains(svc.KeptVersions(), v) && released(v)
}

// releasedSlot reports whether an agent's stored report has the slot of
// the version of the service with a release of that version.
func releasedSlot(reports map[string][]api.ServiceStatus, service, version string) bool {
	slot := state.SlotName(version)
	for _, statuses := range reports {
		for _, s := range statuses {
			if s.Service == service && s.Slot == slot && s.Released != nil && s.Released.Artifact.Version == version {
				return true
			}
		}
	}
	return false
}

// dropGone drops from the target every kept version whose check answered missing on an agent where its unit
// would be created or updated, with the warning; a missing answer where the unit is converged and recorded
// as the same release is ignored.
func (b *build) dropGone(reports map[string][]api.ServiceStatus) {
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		svc := b.target.Services[name]
		var gone []string
		for _, u := range b.units[name] {
			if !u.Current && b.goneOnSomeAgent(u, reports) {
				gone = append(gone, u.Spec.Artifact.Version)
			}
		}
		if len(gone) == 0 {
			continue
		}
		svc.Kept = slices.DeleteFunc(slices.Clone(svc.Kept), func(k state.Kept) bool { return slices.Contains(gone, k.Version) })
		b.setService(name, svc)
		for _, version := range gone {
			b.forget(name, state.SlotName(version))
			b.warnings = append(b.warnings,
				fmt.Sprintf("service %s: kept version %s is gone from the registry and is not kept", name, version))
		}
	}
}

// goneOnSomeAgent reports whether the check of the unit answered missing
// on an agent where the unit would be created or updated.
func (b *build) goneOnSomeAgent(u state.Unit, reports map[string][]api.ServiceStatus) bool {
	for _, agent := range b.placed[u.Service] {
		got := b.answers[key{agent, u.Service, u.Slot}]
		if got == nil || !got.missing {
			continue
		}
		var from *state.Service
		for _, r := range reports[agent] {
			if r.Service == u.Service && r.Slot == u.Slot {
				from = r.Released
			}
		}
		if act, ok := b.action(agent, u, from); ok && act.Action != state.None {
			return true
		}
	}
	return false
}

// forget leaves out a unit that is no longer in the target: from what is
// asked about and from the answers.
func (b *build) forget(service, slot string) {
	for agent, units := range b.runnable {
		b.runnable[agent] = slices.DeleteFunc(units, func(u state.Unit) bool { return u.Service == service && u.Slot == slot })
	}
	for _, agent := range b.placed[service] {
		delete(b.answers, key{agent, service, slot})
	}
}
