package planner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/schema"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The names of the checks, in the order a plan lists them.
const (
	CheckState     = "state"
	CheckPlacement = "placement"
	CheckArtifact  = "artifact"
	CheckSecrets   = "secrets"
)

var checkOrder = []string{CheckState, CheckPlacement, CheckArtifact, CheckSecrets}

// The kinds of the tasks a plan runs.
const (
	taskCheck  = "check"
	taskStatus = "status"
)

// key names a unit on an agent: a service and its slot ("" for a service
// without keep_versions).
type key struct{ agent, service, slot string }

// answers is what one agent said about one unit.
type answers struct {
	check   *module.CheckResponse  // nil when the check failed or did not run
	status  *module.StatusResponse // nil when the status failed or did not run
	missing bool                   // the check of a kept version found no artifact (see dropGone)
}

// build is the work of one Build: the target, the agents and what was found.
type build struct {
	product, environment string
	target               *state.State
	agents               []api.Agent // of the pair, by name
	instances            map[string]string
	online               map[string]bool         // by agent name
	placed               map[string][]string     // by service: agent names, sorted
	units                map[string][]state.Unit // by service: the target's units, in their order
	runnable             map[string][]state.Unit // by agent: units to ask about, by service, then in their order
	timeoutMS            int64
	unresolved           map[string]bool // services whose secrets failed the check: not asked about
	unread               bool            // the secrets provider could not be read (see Plan.SecretsUnread)

	mu       sync.Mutex
	details  map[string][]string // by check name
	warnings []string
	answers  map[key]*answers
}

// setService puts a service into the target and refreshes its units.
func (b *build) setService(name string, svc state.Service) {
	b.target.Services[name] = svc
	b.units[name] = svc.Units(name)
}

func (b *build) detail(check, format string, a ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.details[check] = append(b.details[check], fmt.Sprintf(format, a...))
}

// checks returns the checks in their order, each with its details sorted.
func (b *build) checks() []api.Check {
	out := make([]api.Check, 0, len(checkOrder))
	for _, name := range checkOrder {
		d := slices.Clone(b.details[name])
		slices.Sort(d)
		out = append(out, api.Check{Name: name, OK: len(d) == 0, Details: d})
	}
	return out
}

// checkModules fills the state check with what can be seen without asking
// the agents: the module of every placed service is installed and its
// params pass the module's schema; for a service with keep_versions, the
// module of every such agent runs slots and no two versions share a slot.
// It records which units are asked about on which agent: those of a
// service that passed, on an agent that passed and is online, unless the
// secrets of the service failed their check.
func (b *build) checkModules() {
	byName := map[string]api.Agent{}
	for _, a := range b.agents {
		byName[a.Name] = a
	}
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		svc := b.target.Services[name]
		var passed []api.Agent
		for _, agent := range b.placed[name] {
			if b.moduleOK(byName[agent], name, svc) {
				passed = append(passed, byName[agent])
			}
		}
		if !b.slotsOK(name, svc, passed) || b.unresolved[name] {
			continue
		}
		for _, a := range passed {
			if b.online[a.Name] {
				b.runnable[a.Name] = append(b.runnable[a.Name], b.units[name]...)
			}
		}
	}
}

// moduleOf is the description of the module installed on the agent.
func moduleOf(a api.Agent, name string) (module.Description, bool) {
	i := slices.IndexFunc(a.Modules, func(d module.Description) bool { return d.Name == name })
	if i < 0 {
		return module.Description{}, false
	}
	return a.Modules[i], true
}

// slotsOK checks, once for the service whatever the number of its agents,
// that its versions do not share a slot and, with keep_versions, that the
// module runs slots on every agent where it is installed.
func (b *build) slotsOK(name string, svc state.Service, agents []api.Agent) bool {
	ok := true
	if err := svc.CheckSlots(); err != nil {
		b.detail(CheckState, "service %s: %v", name, err)
		ok = false
	}
	noSlots := func(a api.Agent) bool {
		d, _ := moduleOf(a, svc.Module)
		return !d.Slots
	}
	if svc.KeepVersions > 0 && slices.ContainsFunc(agents, noSlots) {
		b.detail(CheckState, "service %s: module %s does not run several versions of a service (keep_versions)", name, svc.Module)
		ok = false
	}
	return ok
}

func (b *build) moduleOK(a api.Agent, name string, svc state.Service) bool {
	d, found := moduleOf(a, svc.Module)
	if !found {
		b.detail(CheckState, "service %s on %s: module %s is not installed", name, a.Name, svc.Module)
		return false
	}
	if svc.Artifact.Digest != "" && !d.Digests {
		b.detail(CheckState, "service %s on %s: module %s does not verify image digests", name, a.Name, svc.Module)
		return false
	}
	p := svc.Params
	if p == nil {
		p = params.Map{}
	}
	if err := schema.Validate(d.ParamsSchema, p); err != nil {
		b.detail(CheckState, "service %s on %s: module %s: %v", name, a.Name, svc.Module, err)
		return false
	}
	return true
}

// ask runs the check and status tasks of every unit: the agents
// concurrently, the tasks of one agent one after another in unit order
// (by service, then the units of a service in their order). It returns the agents
// that were not done when ctx ended, by name.
func (b *build) ask(ctx context.Context, run TaskRunner) []string {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		silent []string
	)
	for agent, units := range b.runnable {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, u := range units {
				if ctx.Err() == nil {
					b.askOne(ctx, run, agent, u)
				}
				if ctx.Err() != nil {
					mu.Lock()
					silent = append(silent, agent)
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	slices.Sort(silent)
	return silent
}

// askOne runs the check and the status of one unit with the unit's spec
// and slot.
func (b *build) askOne(ctx context.Context, run TaskRunner, agent string, u state.Unit) {
	svc, name := u.Spec, u.Name()
	task := func(kind string) api.Task {
		spec := svc
		return api.Task{Kind: kind, Instance: b.instances[agent], Product: b.product, Environment: b.environment, Service: u.Service,
			Slot: u.Slot, Spec: &spec, TimeoutMS: b.timeoutMS}
	}
	got := &answers{}
	var res api.TaskResult
	var err error
	if u.Current || b.target.VerifiedRelease == 0 || svc.Artifact.Digest != "" {
		res, err = run.Run(ctx, agent, task(taskCheck), nil)
		got.check, got.missing = b.checkAnswer(agent, u, svc, res, err)
	}
	// The status is asked about what the plan would release: a target
	// without a revision gets the one the check found (checkRevisions
	// fills the target the same way).
	if svc.Artifact.Revision == "" && got.check != nil && got.check.Artifact != nil {
		svc.Artifact.Revision = got.check.Artifact.Revision
	}
	res, err = run.Run(ctx, agent, task(taskStatus), nil)
	got.status = b.statusAnswer(agent, name, res, err)
	if s := got.status; s != nil && s.Converged && !liveMatches(svc.Artifact, s.Version, s.Digest) {
		b.detail(CheckArtifact, "service %s on %s: live version or digest does not match the target", name, agent)
	}
	b.mu.Lock()
	b.answers[key{agent, u.Service, u.Slot}] = got
	b.mu.Unlock()
}

// checkAnswer turns the result of a check task into the module's answer,
// or into a detail of the artifact check (nil answer). Warnings of the
// module become plan warnings. An artifact that does not exist is no
// detail for a unit of a kept version: missing is true instead, and
// dropGone decides.
func (b *build) checkAnswer(agent string, u state.Unit, svc state.Service, res api.TaskResult, err error) (_ *module.CheckResponse, missing bool) {
	name := u.Name()
	if err != nil {
		b.detail(CheckArtifact, "service %s on %s: %v", name, agent, err)
		return nil, false
	}
	if res.Check != nil {
		b.mu.Lock()
		for _, w := range res.Check.Warnings {
			b.warnings = append(b.warnings, fmt.Sprintf("service %s on %s: %s", name, agent, w))
		}
		b.mu.Unlock()
	}
	switch {
	case res.Check != nil && res.Check.Missing && !u.Current && b.target.VerifiedRelease == 0:
		return nil, true
	case res.Check != nil && res.Check.Missing:
		msg := fmt.Sprintf("the artifact %s:%s does not exist", svc.Artifact.Ref, svc.Artifact.Version)
		if res.Check.Error != nil && res.Check.Error.Message != "" {
			msg = res.Check.Error.Message
		} else if res.Error != "" {
			msg = res.Error
		}
		b.detail(CheckArtifact, "service %s on %s: %s", name, agent, msg)
		return nil, false
	case !res.OK:
		b.detail(CheckArtifact, "service %s on %s: %s", name, agent, failure(res, "check"))
		return nil, false
	case res.Check == nil:
		b.detail(CheckArtifact, "service %s on %s: the agent sent no answer", name, agent)
		return nil, false
	}
	if svc.Artifact.Digest != "" && (res.Check.Artifact == nil || res.Check.Artifact.Digest != svc.Artifact.Digest) {
		b.detail(CheckArtifact, "service %s on %s: the agent did not confirm the verified digest", name, agent)
	}
	return res.Check, false
}

// statusAnswer turns the result of a status task into the module's answer,
// or into a detail of the state check (nil answer): the state of the host
// is then unknown, never taken as empty. name is the unit's (Unit.Name).
func (b *build) statusAnswer(agent, name string, res api.TaskResult, err error) *module.StatusResponse {
	switch {
	case err != nil:
		b.detail(CheckState, "service %s on %s: status: %v", name, agent, err)
	case !res.OK:
		b.detail(CheckState, "service %s on %s: status: %s", name, agent, failure(res, "status"))
	case res.Status == nil:
		b.detail(CheckState, "service %s on %s: status: the agent sent no answer", name, agent)
	default:
		return res.Status
	}
	return nil
}

func failure(res api.TaskResult, kind string) string {
	if res.Error != "" {
		return res.Error
	}
	return "the " + kind + " failed without saying why"
}

// checkRevisions compares, unit by unit, the artifacts the agents found
// with the target and with each other, and fills a revision the target
// does not name: the artifact's for the current unit, the kept entry's for
// a unit of a kept version.
func (b *build) checkRevisions() {
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		for i, u := range b.units[name] {
			if rev := b.unitRevision(u); rev != "" {
				b.setRevision(name, i, rev)
			}
		}
	}
}

// unitRevision checks the artifacts the agents found for one unit and
// returns the revision they agree on when the target names none ("" when
// it names one or nobody found one).
func (b *build) unitRevision(u state.Unit) string {
	want, name := u.Spec.Artifact.Revision, u.Name()
	var rev, dig agreement
	for _, agent := range b.placed[u.Service] {
		got := b.answers[key{agent, u.Service, u.Slot}]
		if got == nil || got.check == nil || got.check.Artifact == nil {
			continue
		}
		a := got.check.Artifact
		if want != "" && a.Revision != "" && a.Revision != want {
			b.detail(CheckArtifact, "service %s on %s: the artifact is built from %s, the state says %s",
				name, agent, a.Revision, want)
		}
		b.agree(&rev, name, "revision", agent, a.Revision)
		b.agree(&dig, name, "digest", agent, a.Digest)
	}
	if want != "" {
		return ""
	}
	return rev.value
}

// setRevision writes the revision of the i-th unit of a service (in Units
// order) to the target: the artifact's for the first, the current one;
// the entry of kept for the others.
func (b *build) setRevision(name string, i int, rev string) {
	svc := b.target.Services[name]
	if i == 0 {
		svc.Artifact.Revision = rev
	} else {
		svc.Kept = slices.Clone(svc.Kept)
		svc.Kept[i-1].Revision = rev
	}
	b.setService(name, svc)
}

// agreement is the first value an agent answered for a unit.
type agreement struct{ agent, value string }

func (b *build) agree(first *agreement, service, what, agent, value string) {
	switch {
	case value == "":
	case first.value == "":
		*first = agreement{agent: agent, value: value}
	case first.value != value:
		b.detail(CheckArtifact, "service %s: agent %s says %s %s, agent %s says %s %s",
			service, first.agent, what, first.value, agent, what, value)
	}
}

// checkSecrets fills the secrets check and resolves the versions of the
// target: a version 0, or every version when latest is set, becomes the
// newest usable one; a given version must be usable. The provider is asked
// for metadata only. A service whose secrets fail is not asked about (its
// tasks would name versions that do not exist); without a provider every
// service with secrets fails. When the provider cannot be read, a secret
// keeps the version the desired revision (desired, nil when none) has for
// it, so that a target that is the desired revision stays it while the
// provider does not answer (the check fails all the same).
func (b *build) checkSecrets(ctx context.Context, meta secrets.Meta, template string, latest bool, desired *state.State) {
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		svc := b.target.Services[name]
		if len(svc.Secrets) == 0 {
			continue
		}
		if meta == nil {
			b.detail(CheckSecrets, "service %s: secrets need a secrets provider, none is configured", name)
			b.unresolved[name] = true
			continue
		}
		var running state.Secrets
		if desired != nil {
			running = desired.Services[name].Secrets
		}
		resolved := make(state.Secrets, len(svc.Secrets))
		for _, secret := range slices.Sorted(maps.Keys(svc.Secrets)) {
			path := secrets.Path(template, b.product, b.environment, name, secret)
			v, ok := b.resolveSecret(ctx, meta, path, name, secret, svc.Secrets[secret], latest)
			if !ok {
				b.unresolved[name] = true
			}
			if v.unread {
				b.unread = true
				if running[secret] != 0 {
					v.version = running[secret]
				}
			}
			resolved[secret] = v.version
		}
		svc.Secrets = resolved
		b.setService(name, svc)
	}
}

// resolved is the version of one secret a target gets; unread is true
// when its latest version was to be found and the provider could not be
// read (not when the secret does not exist).
type resolved struct {
	version int
	unread  bool
}

// resolveSecret is the version of one secret the target gets, and whether
// it passed; a failure is a detail of the secrets check.
func (b *build) resolveSecret(ctx context.Context, meta secrets.Meta, path, service, secret string, version int, latest bool) (resolved, bool) {
	fail := func(err error) (resolved, bool) {
		if errors.Is(err, secrets.ErrNotFound) {
			b.detail(CheckSecrets, "service %s: secret %s does not exist", service, secret)
		} else {
			b.detail(CheckSecrets, "service %s: secret %s cannot read: %v", service, secret, err)
		}
		return resolved{version: version}, false
	}
	if version == 0 || latest {
		n, err := meta.Latest(ctx, path)
		if err != nil {
			r, ok := fail(err)
			// Only a version to be found is taken from the desired
			// revision; a version the source names stays.
			r.unread = !errors.Is(err, secrets.ErrNotFound)
			return r, ok
		}
		return resolved{version: n}, true
	}
	usable, err := meta.Usable(ctx, path, version)
	if errors.Is(err, secrets.ErrVersionNotFound) {
		b.detail(CheckSecrets, "service %s: secret %s version %d does not exist", service, secret, version)
		return resolved{version: version}, false
	}
	if err != nil {
		return fail(err)
	}
	if !usable {
		b.detail(CheckSecrets, "service %s: secret %s version %d is deleted or destroyed", service, secret, version)
	}
	return resolved{version: version}, usable
}
