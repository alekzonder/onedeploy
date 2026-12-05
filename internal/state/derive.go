package state

import (
	"fmt"
	"maps"
	"slices"

	"github.com/alekzonder/onedeploy/internal/release"
)

// Derive builds the state of one environment from a release. pins maps a
// service to a version. Secret versions are left 0; Artifact.Revision is the
// release's, or "" for a pinned or fixed version.
func Derive(rel *release.Release, number int, environment string, pins map[string]string) (*State, error) {
	resolved, err := rel.Spec.Resolve(environment)
	if err != nil {
		return nil, err
	}
	s := &State{
		Format:      Format,
		Product:     rel.Product,
		Environment: environment,
		Source:      fmt.Sprintf("release %d", number),
		Services:    map[string]Service{},
	}
	for _, name := range slices.Sorted(maps.Keys(resolved)) {
		r := resolved[name]
		svc := Service{Module: r.Module, Where: r.Where}
		if len(r.Params) > 0 {
			svc.Params = r.Params.Clone()
		}
		if len(r.Secrets) > 0 {
			svc.Secrets = Secrets{}
			for _, secret := range r.Secrets {
				svc.Secrets[secret] = 0
			}
		}
		if r.Artifact != nil {
			svc.Artifact = Artifact{Ref: r.Artifact.Ref, Version: r.Artifact.Version}
		} else {
			a, ok := rel.Artifacts[r.Build]
			if !ok {
				return nil, fmt.Errorf("service %s: the release has no artifact of build %q", name, r.Build)
			}
			if a.Module != r.Module {
				return nil, fmt.Errorf("service %s: module %s, but the artifact of build %q is of module %s", name, r.Module, r.Build, a.Module)
			}
			svc.Artifact = Artifact{Ref: a.Ref, Version: a.Version, Revision: a.Revision}
		}
		if v, ok := pins[name]; ok {
			svc.Artifact.Version = v
			svc.Artifact.Revision, svc.Artifact.Modified = "", false
		}
		s.Services[name] = svc
	}
	return s, nil
}
