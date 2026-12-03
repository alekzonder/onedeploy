// Package modules finds modules on disk and runs them.
package modules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// The range of module protocol versions this onedeploy can talk to.
const (
	MinProtocol = 1
	MaxProtocol = module.ProtocolVersion
)

// Prefix is the file name prefix of every module executable.
const Prefix = "onedeploy-"

var describeTimeout = 5 * time.Second

// ErrIncompatible means a module speaks a protocol version outside the
// supported range.
var ErrIncompatible = errors.New("incompatible protocol")

// ErrNotInstalled means there is no module with that name in the directory.
var ErrNotInstalled = errors.New("module is not installed")

// Info is a module found on disk together with its self-description.
type Info struct {
	Path string
	module.Description
}

// CompatError explains why an incompatible module cannot be used; nil when
// it can.
func (i *Info) CompatError() error {
	if i.Protocol >= MinProtocol && i.Protocol <= MaxProtocol {
		return nil
	}
	return fmt.Errorf("%w: module %q speaks protocol %d, this onedeploy supports %d..%d; update the module or onedeploy",
		ErrIncompatible, i.Name, i.Protocol, MinProtocol, MaxProtocol)
}

// Path returns where the module with the given name lives in dir.
func Path(dir, name string) string {
	return filepath.Join(dir, Prefix+name)
}

// List describes every module executable in dir. A missing directory is an
// empty list. What is not an executable file is skipped; executable files
// that are not usable modules are reported in errs.
func List(ctx context.Context, dir string) (infos []*Info, errs []error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			errs = append(errs, err)
		}
		return nil, errs
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, Prefix) || strings.HasSuffix(name, ".tmp") {
			continue
		}
		path := filepath.Join(dir, name)
		// What is not an executable file is not a module: a directory or
		// a copy such as onedeploy-docker.bak is skipped, not reported.
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		if err := names.Check("module", strings.TrimPrefix(name, Prefix)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		info, err := describe(ctx, path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if want := strings.TrimPrefix(name, Prefix); info.Name != want {
			errs = append(errs, fmt.Errorf("%s: the module calls itself %q, the file name says %q", path, info.Name, want))
			continue
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(a, b int) bool { return infos[a].Name < infos[b].Name })
	return infos, errs
}

// Load describes the module with the given name and checks that it can be
// used: it exists, is the module its file name says, and speaks a supported
// protocol version. A name that is not a plain name (see internal/names)
// is refused: it could point outside dir.
func Load(ctx context.Context, dir, name string) (*Info, error) {
	if err := names.Check("module", name); err != nil {
		return nil, err
	}
	path := Path(dir, name)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("%w: %s (looked for %s in %s)", ErrNotInstalled, name, filepath.Base(path), dir)
	}
	info, err := describe(ctx, path)
	if err != nil {
		return nil, err
	}
	if info.Name != name {
		return nil, fmt.Errorf("%s: the module calls itself %q, the file name says %q", path, info.Name, name)
	}
	if err := info.CompatError(); err != nil {
		return nil, err
	}
	return info, nil
}
