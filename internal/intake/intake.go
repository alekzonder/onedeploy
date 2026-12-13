// Package intake takes releases into the master: the release documents
// pushed through the API (Accept: parsed, checked, stored once per content,
// or refused without storing), and the
// set of a product the master reads in a docker registry (Reader, Set)
// and keeps looking at (Watcher).
package intake

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// By is the name the releases taken from the registry are recorded under
// in the audit log; no user token may have it.
const By = "registry"

// Tag is the tag of every image of a set the master reads.
const Tag = "latest"

// UnusableError is a document that cannot be a release: it does not
// parse, or it is of another product. Nothing is stored for it.
type UnusableError struct{ Reason string }

func (e *UnusableError) Error() string { return e.Reason }

// Accept takes a release document of a product pushed by the token by. A
// usable one is stored, unless a release of the same content is stored
// already (added false); an unusable one is refused with an
// *UnusableError and stored nowhere, so it takes no number. Any other
// error is an unknown product or a failure of the store.
func Accept(st *store.Store, cfg *config.Config, product string, doc []byte, by string) (row store.ReleaseRow, added bool, err error) {
	if _, ok := cfg.Products[product]; !ok {
		return store.ReleaseRow{}, false, fmt.Errorf("unknown product %s", product)
	}
	anyStrict, all := manifestPolicy(cfg.Products[product])
	if all {
		return row, false, &UnusableError{Reason: store.ErrProofRequired.Error()}
	}
	rel, err := release.Parse(doc)
	if err != nil {
		return store.ReleaseRow{}, false, &UnusableError{Reason: err.Error()}
	}
	if rel.Product != product {
		return store.ReleaseRow{}, false, &UnusableError{Reason: fmt.Sprintf("the release is of product %s, not of %s", rel.Product, product)}
	}
	if !anyStrict {
		return st.AddRelease(rel, doc, store.MadeByPush, by)
	}
	row, added, err = st.AddProvenRelease(rel, doc, store.MadeByPush, by, nil)
	if errors.Is(err, store.ErrProofRequired) {
		err = &UnusableError{Reason: err.Error()}
	}
	return row, added, err
}

// Detail is the audit detail of what Accept did.
func Detail(row store.ReleaseRow, added bool) string {
	if added && row.Revision != "" {
		return fmt.Sprintf("release %d added, revision %s", row.Number, row.Revision)
	}
	if added {
		return fmt.Sprintf("release %d added", row.Number)
	}
	return fmt.Sprintf("release %d already stored with the same content", row.Number)
}

// ReadPassword reads a password file: a regular file; one trailing line
// break is not part of the password. Errors name the file, never the
// content.
func ReadPassword(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("registry.password_file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("registry.password_file %s: not a regular file", path)
	}
	if fi.Size() > 64<<10 {
		return "", fmt.Errorf("registry.password_file %s: larger than 64 KiB", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("registry.password_file: %w", err)
	}
	pw := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if pw == "" {
		return "", errors.New("registry.password_file " + path + " is empty")
	}
	return pw, nil
}
