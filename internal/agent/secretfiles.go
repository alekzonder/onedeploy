package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/state"
)

// checkSecrets refuses secrets that cannot name a file: a name that breaks
// the naming rule, a version below 1. The master is not trusted blindly.
func checkSecrets(sec state.Secrets) error {
	for _, name := range slices.Sorted(maps.Keys(sec)) {
		if err := names.CheckSecret(name); err != nil {
			return err
		}
		if v := sec[name]; v < 1 {
			return fmt.Errorf("secret %s: version %d must be 1 or more", name, v)
		}
	}
	return nil
}

// deliverSecrets makes sure that the file <dir>/<name>/<version> exists for
// every secret of the task's spec: a file that is there already is neither
// read again nor rewritten; a missing one is read from the provider at the
// reference the master sent. Errors name the secret, never its value.
func (a *Agent) deliverSecrets(ctx context.Context, t api.Task, dir string) error {
	refs := map[string]api.SecretRef{}
	for _, r := range t.Secrets {
		refs[r.Name] = r
	}
	for _, name := range slices.Sorted(maps.Keys(t.Spec.Secrets)) {
		want := t.Spec.Secrets[name]
		r, ok := refs[name]
		switch {
		case !ok:
			return fmt.Errorf("secret %s: the master sent no reference for it", name)
		case r.Version != want:
			return fmt.Errorf("secret %s: the master sent version %d for version %d of the spec", name, r.Version, want)
		}
		if err := a.writeSecret(ctx, dir, r); err != nil {
			return fmt.Errorf("secret %s: %w", name, err)
		}
	}
	return nil
}

// writeSecret writes one version file unless it is there: directories
// 0700, the file 0444, written to a temporary file, synced and renamed.
func (a *Agent) writeSecret(ctx context.Context, dir string, r api.SecretRef) error {
	file := filepath.Join(dir, r.Name, strconv.Itoa(r.Version))
	fi, err := os.Lstat(file)
	switch {
	case err == nil && fi.Mode().IsRegular():
		return nil
	case err == nil:
		return fmt.Errorf("%s is not a regular file", file)
	case !errors.Is(err, os.ErrNotExist):
		return err
	case a.secrets == nil:
		return errors.New("this agent has no secrets provider")
	}
	value, err := a.secrets.Read(ctx, r.Path, r.Version)
	if err != nil {
		return err
	}
	for _, d := range []string{dir, filepath.Dir(file)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return writeSecretFile(file, value, 0o444)
}

// writeSecretFile writes a version file durably: synced before the rename
// and the directory after it. A file that is there is taken as delivered
// and never rewritten, so a power loss must not leave it empty.
var writeSecretFile = fsutil.WriteFileDurable

// pruneSecrets removes from dir every version file, and every secret's
// directory, that neither keep set names.
func pruneSecrets(dir string, keep ...state.Secrets) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		named := map[string]bool{}
		for _, k := range keep {
			if v, ok := k[e.Name()]; ok {
				named[strconv.Itoa(v)] = true
			}
		}
		sub := filepath.Join(dir, e.Name())
		if len(named) == 0 {
			errs = append(errs, os.RemoveAll(sub))
			continue
		}
		files, err := os.ReadDir(sub)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			if !named[f.Name()] {
				errs = append(errs, os.RemoveAll(filepath.Join(sub, f.Name())))
			}
		}
	}
	return errors.Join(errs...)
}
