package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/schema"
	"github.com/alekzonder/onedeploy/internal/spec"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The kinds of documents validate knows.
const (
	kindSpec    = "spec"
	kindRelease = "release"
	kindState   = "state"
)

func (a *app) validateCmd() *cobra.Command {
	var kind, modulesDir string
	cmd := &cobra.Command{
		Use:   "validate <file>...",
		Short: "Check .onedeploy.yaml, release and state documents",
		Long: `Reads each file as the strict document it is and reports OK or FAIL for it.
The kind is taken from --kind, else guessed from the top-level keys only:
format and artifacts make a release, format and environment make a state,
anything else is a product file (.onedeploy.yaml). A file that is not YAML
fails without a kind.

Without --modules only the document itself is checked. With --modules every
service's params are also checked against the params schema of its module in
that directory: for a product file in every environment (a service in no
environment: with its defaults and own params), for a release in its
embedded product file, for a state in each service.

Exit codes: 0 every file is valid, 1 some file is not, 2 bad arguments.`,
		Example: "  onedeploy validate .onedeploy.yaml\n" +
			"  onedeploy validate release.yaml state.yaml --modules /usr/lib/onedeploy/modules",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("validate needs at least one file")
			}
			switch kind {
			case "", kindSpec, kindRelease, kindState:
				return nil
			}
			return fmt.Errorf("invalid --kind %q: must be spec, release or state", kind)
		},
		RunE: func(cmd *cobra.Command, files []string) error {
			v := &validator{ctx: cmd.Context(), dir: modulesDir, check: cmd.Flags().Changed("modules"),
				loaded: map[string]*loadedModule{}}
			failed := 0
			for _, file := range files {
				k, err := v.file(file, kind)
				if err != nil {
					failed++
					fmt.Fprintf(a.stdout, "FAIL  %s\n%s\n", file, indent(err.Error()))
					continue
				}
				if v.check {
					k += ", params checked"
				}
				fmt.Fprintf(a.stdout, "OK  %s  (%s)\n", file, k)
			}
			if failed > 0 {
				fmt.Fprintf(a.stderr, "onedeploy: %d of %d files failed\n", failed, len(files))
				return &exitError{code: exitFailed}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "kind of the documents: spec, release or state (default: guessed per file)")
	cmd.Flags().StringVar(&modulesDir, "modules", modules.DefaultDir(), "directory with the modules; when given, params are checked against their schemas (default: $"+modules.DirEnv+", else the platform default)")
	return cmd
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "    " + l
	}
	return strings.Join(lines, "\n")
}

// loadedModule is a module looked up once per run.
type loadedModule struct {
	info *modules.Info
	err  error
}

type validator struct {
	ctx    context.Context
	dir    string
	check  bool // check params against module schemas
	loaded map[string]*loadedModule
}

// file validates one file and returns the kind it was validated as.
func (v *validator) file(path, kind string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if kind == "" {
		if kind, err = guessKind(data); err != nil {
			return "", err
		}
	}
	switch kind {
	case kindRelease:
		rel, err := release.Parse(data)
		if err != nil {
			return kind, err
		}
		return kind, v.spec(rel.Spec)
	case kindState:
		st, err := state.Parse(data)
		if err != nil {
			return kind, err
		}
		return kind, v.state(st)
	default:
		f, err := spec.Parse(data)
		if err != nil {
			return kindSpec, err
		}
		return kindSpec, v.spec(f)
	}
}

// guessKind looks at the top-level keys of a document and nothing below
// them, so that an error inside is reported by the parser of its kind. A
// document that is not YAML is of no kind: the error says why.
func guessKind(data []byte) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("the kind of the document is unknown: %w", err)
	}
	top := map[string]bool{}
	if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
		m := doc.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			top[m.Content[i].Value] = true
		}
	}
	switch {
	case top["format"] && top["artifacts"]:
		return kindRelease, nil
	case top["format"] && top["environment"]:
		return kindState, nil
	}
	return kindSpec, nil
}

// spec checks the params of every service in every environment.
func (v *validator) spec(f *spec.File) error {
	if !v.check {
		return nil
	}
	envs := map[string]bool{}
	for _, s := range f.Services {
		for name := range s.Environments {
			envs[name] = true
		}
	}
	var problems []string
	for _, env := range slices.Sorted(maps.Keys(envs)) {
		resolved, err := f.Resolve(env)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(resolved)) {
			r := resolved[name]
			if err := v.params(r.Module, r.Params); err != nil {
				problems = append(problems, fmt.Sprintf("environment %q, service %q: %v", env, name, err))
			}
		}
	}
	// A service that is in no environment is never resolved above: check
	// what it would get from the defaults and its own params.
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		s := f.Services[name]
		if len(s.Environments) > 0 {
			continue
		}
		module := s.Module
		if module == "" {
			module = f.Defaults.Module
		}
		if err := v.params(module, params.Merge(f.Defaults.Params, s.Params)); err != nil {
			problems = append(problems, fmt.Sprintf("service %q (in no environment): %v", name, err))
		}
	}
	return joinProblems(problems)
}

// state checks the params of each service.
func (v *validator) state(st *state.State) error {
	if !v.check {
		return nil
	}
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(st.Services)) {
		svc := st.Services[name]
		if err := v.params(svc.Module, svc.Params); err != nil {
			problems = append(problems, fmt.Sprintf("service %q: %v", name, err))
		}
	}
	return joinProblems(problems)
}

func joinProblems(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "\n"))
}

// params checks params against the schema of the module.
func (v *validator) params(module string, p params.Map) error {
	m, ok := v.loaded[module]
	if !ok {
		m = &loadedModule{}
		m.info, m.err = modules.Load(v.ctx, v.dir, module)
		if errors.Is(m.err, modules.ErrNotInstalled) {
			m.err = fmt.Errorf("module %q is not installed (looked for %s%s in %s)", module, modules.Prefix, module, v.dir)
		}
		v.loaded[module] = m
	}
	if m.err != nil {
		return m.err
	}
	if p == nil {
		p = params.Map{}
	}
	if err := schema.Validate(m.info.ParamsSchema, p); err != nil {
		return fmt.Errorf("module %q: %w", module, err)
	}
	return nil
}
