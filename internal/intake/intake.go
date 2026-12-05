// Package intake takes releases into the master: the release documents
// pushed through the API (Accept: parsed, checked, stored as accepted once
// per content or as rejected with the reason once per document), and the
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

// AuditAction is the audit action of a release taken, pushed or read from
// the registry alike.
const AuditAction = "release.push"

// Tag is the tag of every image of a set the master reads.
const Tag = "latest"

// Accept takes a release document of a product. A usable one is stored as
// accepted, unless a release of the same content is stored already
// (added false); an unusable one (it does not parse, or it is of another
// product) is stored as rejected with the reason, unless the same bytes
// are stored as rejected already. A rejected document is parsed again on
// every call: one that became valid is accepted. err is an unknown product
// or a failure of the store, never a reason to reject.
func Accept(st *store.Store, cfg *config.Config, product string, doc []byte, by string) (row store.ReleaseRow, added bool, err error) {
	if _, ok := cfg.Products[product]; !ok {
		return store.ReleaseRow{}, false, fmt.Errorf("unknown product %s", product)
	}
	rel, unusable := release.Parse(doc)
	if unusable == nil && rel.Product != product {
		unusable = fmt.Errorf("the release is of product %s, not of %s", rel.Product, product)
	}
	if unusable != nil {
		return st.AddRejectedRelease(product, unusable.Error(), doc)
	}
	return st.AddRelease(rel, doc, store.MadeByPush, by)
}

// Detail is the audit detail of what Accept did.
func Detail(row store.ReleaseRow, added bool) string {
	switch {
	case row.Status == store.ReleaseRejected && added:
		return fmt.Sprintf("release %d rejected: %s", row.Number, row.Reason)
	case row.Status == store.ReleaseRejected:
		return fmt.Sprintf("release %d already stored as rejected: %s", row.Number, row.Reason)
	case added:
		return fmt.Sprintf("release %d added, revision %s", row.Number, row.Revision)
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
