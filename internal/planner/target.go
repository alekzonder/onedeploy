package planner

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The kinds of a Source.
const (
	// SourceAuto is automation's target: the eligible release (see
	// Eligible) with the pins of the pair.
	SourceAuto     = "auto"
	SourceLatest   = "latest"
	SourceRelease  = "release"
	SourceRevision = "revision"
	SourceFile     = "file"
	SourceRetry    = "retry"
)

// Source says where the target of a plan comes from.
type Source struct {
	// Kind is auto, latest, release, revision, file or retry.
	Kind string
	// Deployment selects a failed deployment for retry.
	Deployment int64
	// Replaces binds the plan to a running deployment, even for a no-op.
	Replaces int64
	// Release names an explicit release or freezes the eligible release for one automation pass.
	Release int
	// Revision is the number of the revision, for Kind revision.
	Revision int
	// State is the state document, for Kind file.
	State []byte
	// LatestSecrets asks for the latest versions of the secrets instead of
	// those written in the file or the revision; it has no effect until a
	// secrets provider exists (stage 3).
	LatestSecrets bool
}

// target is the state a plan leads to, with the text of its source and the
// warnings found while it was read.
type target struct {
	retryOf  int64
	state    *state.State
	source   string
	warnings []string
}

// target reads the target of the source. desired is the desired revision
// of the pair; nil before the first.
func (p *Planner) target(product, environment string, src Source, desired *store.RevisionRow) (*target, error) {
	cfg := p.cfg.Products[product].Environments[environment]
	if cfg.RequireDeployConfig && src.Kind == SourceFile {
		return nil, cannotPlan("%s/%s requires a verified deploy-config; a state file cannot be applied", product, environment)
	}
	var (
		t   *target
		err error
	)
	switch src.Kind {
	case SourceAuto:
		if src.Release > 0 {
			t, err = p.fromRelease(product, environment, src.Release)
		} else {
			t, err = p.fromAuto(product, environment)
		}
	case SourceLatest:
		t, err = p.fromLatest(product, environment)
	case SourceRelease:
		t, err = p.fromRelease(product, environment, src.Release)
	case SourceRevision:
		t, err = p.fromRevision(product, environment, src.Revision)
	case SourceFile:
		t, err = p.fromFile(product, environment, src.State, desired)
	case SourceRetry:
		t, err = p.fromRetry(product, environment, src.Deployment)
	default:
		return nil, cannotPlan("unknown source %q", src.Kind)
	}
	if err != nil {
		return nil, err
	}
	if cfg.RequireDeployConfig && cfg.After != "" && src.Kind != SourceRevision && src.Kind != SourceRetry {
		n, err := p.Eligible(product, environment)
		if err != nil {
			return nil, err
		}
		if n == 0 || n != t.state.VerifiedRelease {
			return nil, cannotPlan("the release must be verified on %s before %s", cfg.After, environment)
		}
	}
	t.state.Revision, t.state.Source = 0, t.source
	switch src.Kind {
	case SourceAuto, SourceLatest, SourceRelease, SourceFile:
		w, err := p.unverified(product, environment, t.state)
		if err != nil {
			return nil, err
		}
		t.warnings = append(t.warnings, w...)
	}
	return t, nil
}

// Eligible returns the release automation brings to the pair, 0 when
// none: for an environment without after the latest accepted release of
// the product, for one with after the last release verified on that
// environment.
func (p *Planner) Eligible(product, environment string) (int, error) {
	cfg := p.cfg.Products[product].Environments[environment]
	if after := cfg.After; after != "" {
		es, err := p.st.EnvState(product, after)
		if err != nil {
			return 0, err
		}
		if cfg.RequireDeployConfig && es.VerifiedRelease > 0 {
			row, err := p.st.Release(product, es.VerifiedRelease)
			if err != nil || row == nil || row.Proof == nil {
				return 0, err
			}
		}
		return es.VerifiedRelease, nil
	}
	row, err := p.latest(product, environment)
	if err != nil || row == nil {
		return 0, err
	}
	return row.Number, nil
}

func (p *Planner) fromAuto(product, environment string) (*target, error) {
	n, err := p.Eligible(product, environment)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		if after := p.cfg.Products[product].Environments[environment].After; after != "" {
			return nil, cannotPlan("no release has been verified on %s yet", after)
		}
		return nil, cannotPlan("no eligible release")
	}
	return p.fromRelease(product, environment, n)
}

// unverified warns, for an environment with after, about every service
// whose target version is not the one the desired revision of the after
// environment has: not what that environment runs now.
func (p *Planner) unverified(product, environment string, target *state.State) ([]string, error) {
	after := p.cfg.Products[product].Environments[environment].After
	if after == "" {
		return nil, nil
	}
	desired, err := p.st.Desired(product, after)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(target.Services)) {
		version := target.Services[name].Artifact.Version
		var there *state.Service
		if desired != nil {
			if svc, ok := desired.State.Services[name]; ok {
				there = &svc
			}
		}
		switch {
		case there == nil:
			out = append(out, fmt.Sprintf("service %s: version %s is not what %s runs now (%s does not run %s)", name, version, after, after, name))
		case there.Artifact.Version != version:
			out = append(out, fmt.Sprintf("service %s: version %s is not what %s runs now (%s runs %s)", name, version, after, after,
				there.Artifact.Version))
		}
	}
	return out, nil
}

// releasePrefix starts the source of a target derived from a release.
const releasePrefix = "release "

// ReleaseSource is the source of a target derived from release number:
// "release <number>".
func ReleaseSource(number int) string {
	return releasePrefix + strconv.Itoa(number)
}

// ReleaseOf is the release a source written by ReleaseSource names; ok is
// false for any other source.
func ReleaseOf(source string) (number int, ok bool) {
	return numberAfter(source, releasePrefix)
}

// numberAfter reads "<prefix><n>", n a number from 1 written as
// strconv.Itoa writes it.
func numberAfter(source, prefix string) (int, bool) {
	rest, found := strings.CutPrefix(source, prefix)
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 || strconv.Itoa(n) != rest {
		return 0, false
	}
	return n, true
}

func (p *Planner) latest(product, environment string) (*store.ReleaseRow, error) {
	if p.cfg.Products[product].Environments[environment].RequireDeployConfig {
		return p.st.LatestProvenRelease(product, 0)
	}
	return p.st.LatestRelease(product)
}

func (p *Planner) fromLatest(product, environment string) (*target, error) {
	row, err := p.latest(product, environment)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, cannotPlan("product %s has no release", product)
	}
	return p.derive(row, environment)
}

func (p *Planner) fromRelease(product, environment string, number int) (*target, error) {
	row, err := p.st.Release(product, number)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, notFound("release %d of %s does not exist", number, product)
	}
	return p.derive(row, environment)
}

// derive builds the target of an accepted release with the pins of the
// pair: a pinned service gets the pinned version.
func (p *Planner) derive(row *store.ReleaseRow, environment string) (*target, error) {
	rel, err := release.Parse(row.Doc)
	if err != nil {
		return nil, fmt.Errorf("release %d of %s: %w", row.Number, row.Product, err)
	}
	pins, err := p.st.Pins(row.Product, environment)
	if err != nil {
		return nil, err
	}
	strict := p.cfg.Products[row.Product].Environments[environment].RequireDeployConfig
	overrides := pins
	if strict {
		if row.Proof == nil {
			return nil, cannotPlan("release %d has no verified deploy-config", row.Number)
		}
		overrides = nil
	}
	st, err := state.Derive(rel, row.Number, environment, overrides)
	if err != nil {
		return nil, cannotPlan("release %d of %s: %v", row.Number, row.Product, err)
	}
	if strict {
		st.VerifiedRelease = row.Number
		for name, svc := range st.Services {
			if v, ok := pins[name]; ok && v != svc.Artifact.Version {
				return nil, cannotPlan("pin of service %s conflicts with verified release %d; remove the pin", name, row.Number)
			}
			svc.Artifact.Digest = row.Proof.Digests[svc.Artifact.Ref]
			if svc.Artifact.Digest == "" {
				return nil, cannotPlan("service %s has no verified digest", name)
			}
			st.Services[name] = svc
		}
	}
	return &target{
		state:    st,
		source:   ReleaseSource(row.Number),
		warnings: append(p.unconfiguredEnvironments(rel), pinWarnings(pins, st, row.Number, environment)...),
	}, nil
}

// pinWarnings says, by service, which pins the target took and which match
// no service the release has in the environment.
func pinWarnings(pins map[string]string, st *state.State, number int, environment string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		if _, ok := st.Services[name]; ok {
			out = append(out, fmt.Sprintf("service %s: pinned to version %s", name, pins[name]))
		} else {
			out = append(out, fmt.Sprintf("pin of service %s (version %s) matches no service of release %d in %s", name, pins[name], number, environment))
		}
	}
	return out
}

// unconfiguredEnvironments warns about every environment the release's
// product file names that the configuration of the master lacks.
func (p *Planner) unconfiguredEnvironments(rel *release.Release) []string {
	configured := p.cfg.Products[rel.Product].Environments
	named := map[string]bool{}
	for _, svc := range rel.Spec.Services {
		for env := range svc.Environments {
			if _, ok := configured[env]; !ok {
				named[env] = true
			}
		}
	}
	var out []string
	for _, env := range slices.Sorted(maps.Keys(named)) {
		out = append(out, fmt.Sprintf("environment %q of the product file is not configured on this master", env))
	}
	return out
}

func (p *Planner) fromRevision(product, environment string, number int) (*target, error) {
	row, err := p.st.Revision(product, environment, number)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, notFound("revision %d of %s/%s does not exist", number, product, environment)
	}
	if p.cfg.Products[product].Environments[environment].RequireDeployConfig {
		row.State.VerifiedRelease, err = p.revisionRelease(row)
		if err != nil {
			return nil, err
		}
	}
	return &target{state: row.State, source: RollbackSource(number)}, nil
}

// rollbackPrefix starts the source of a revision planned from another one.
const rollbackPrefix = "rollback to "

// RollbackSource is the source of a target taken from revision number:
// "rollback to <number>".
func RollbackSource(number int) string {
	return rollbackPrefix + strconv.Itoa(number)
}

// RollbackOf is the revision a source written by RollbackSource names; ok
// is false for any other source.
func RollbackOf(source string) (number int, ok bool) {
	return numberAfter(source, rollbackPrefix)
}

func (p *Planner) fromFile(product, environment string, doc []byte, desired *store.RevisionRow) (*target, error) {
	st, err := state.Parse(doc)
	if err != nil {
		return nil, cannotPlan("%v", err)
	}
	if st.Product != product || st.Environment != environment {
		return nil, cannotPlan("the file is for %s/%s, the plan is for %s/%s", st.Product, st.Environment, product, environment)
	}
	t := &target{state: st, source: "manual"}
	w, err := p.outdatedFile(product, environment, st.Revision, desired)
	if err != nil {
		return nil, err
	}
	if w != "" {
		t.warnings = append(t.warnings, w)
	}
	return t, nil
}

// outdatedFile is the warning about a file exported from a revision other
// than the desired one; "" when there is none.
func (p *Planner) outdatedFile(product, environment string, n int, desired *store.RevisionRow) (string, error) {
	m := 0
	if desired != nil {
		m = desired.Number
	}
	if n == 0 || n == m {
		return "", nil
	}
	row, err := p.st.Revision(product, environment, n)
	if err != nil {
		return "", err
	}
	if row == nil {
		return fmt.Sprintf("the file names revision %d, which this master does not have", n), nil
	}
	if n > m {
		return "", nil
	}
	var lines []string
	for _, c := range state.Diff(row.State.Services, desired.State.Services) {
		if c.Action != state.None {
			lines = append(lines, c.Summary())
		}
	}
	changed := strings.Join(lines, "; ")
	if changed == "" {
		changed = "no service changed"
	}
	return fmt.Sprintf("the file was exported from revision %d, the environment is at %d; changed since: %s", n, m, changed), nil
}

func (p *Planner) fromRetry(product, environment string, id int64) (*target, error) {
	var last *api.Plan
	if id == 0 {
		plans, err := p.st.Plans(product, environment, 1)
		if err != nil {
			return nil, err
		}
		if len(plans) == 0 {
			return nil, cannotPlan("no plan of %s/%s yet", product, environment)
		}
		last = &plans[0]
		if last.Status != StatusFailed || last.Target == nil {
			return nil, cannotPlan("nothing to retry: the last plan of %s/%s did not fail", product, environment)
		}
		id = last.DeploymentID
		if id == 0 {
			id = last.RetryOf
		}
	}
	deps, err := p.st.Deployments(product, environment, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		if d.Status == "running" {
			return nil, cannotPlan("deployment %d is running for %s/%s", d.ID, product, environment)
		}
		if id == 0 {
			break
		}
		if d.ID == id {
			if d.Status != "failed" {
				return nil, cannotPlan("deployment %d did not fail", id)
			}
			last, err = p.st.Plan(d.PlanID)
			if err != nil {
				return nil, err
			}
			break
		}
		if d.ID > id && d.Status == "applied" {
			return nil, cannotPlan("deployment %d was applied since deployment %d; use rollback instead", d.ID, id)
		}
	}
	if last == nil || last.Target == nil || last.DeploymentID != id {
		return nil, notFound("no failed deployment %d of %s/%s", id, product, environment)
	}
	if n, ok := ReleaseOf(last.Source); ok {
		es, err := p.st.EnvState(product, environment)
		if err != nil {
			return nil, err
		}
		if es.VerifiedRelease > n {
			return nil, cannotPlan("release %d is already verified; use rollback instead", es.VerifiedRelease)
		}
		if err := p.checkAfter(product, environment, n); err != nil {
			return nil, err
		}
	}
	return &target{state: last.Target, source: last.Source, retryOf: id}, nil
}

func (p *Planner) checkAfter(product, environment string, n int) error {
	after := p.cfg.Products[product].Environments[environment].After
	if after == "" {
		return nil
	}
	eligible, err := p.Eligible(product, environment)
	if err != nil {
		return err
	}
	if n != eligible {
		return cannotPlan("release %d must be verified on %s before %s", n, after, environment)
	}
	return nil
}
