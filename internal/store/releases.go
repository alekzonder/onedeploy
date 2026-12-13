package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
)

// releaseAccepted is written in the status column, which stays from the
// first schema: every release stored is accepted.
const releaseAccepted = "accepted"

// How a release came to be (ReleaseRow.MadeBy).
const (
	MadeByReport   = "report"   // the master made it from a run report of the builder
	MadeByRegistry = "registry" // the master made it from versions in the registry that no report named
	MadeByCreate   = "create"   // a person or a pipeline asked the master to make it
	MadeByPush     = "push"     // a release document pushed to the master
)

// Proof binds the release to the registry manifests verified at intake.
type Proof struct {
	Version           string            `json:"version"`
	DescriptionDigest string            `json:"description_digest"`
	Digests           map[string]string `json:"digests"`
}

// ReleaseRow is a row of releases.
type ReleaseRow struct {
	Proof             *Proof
	Product           string
	Number            int
	Revision, Digest  string
	Subject           string
	Created, Received time.Time // Created is the time in the document, Received is when the master got it
	Doc               []byte    // the YAML as received
	MadeBy            string    // MadeByReport, MadeByRegistry, MadeByCreate or MadeByPush
	By                string    // the token of create and push; empty for the master's own
}

const releaseColumns = `product, number, revision, digest, subject, created, received, status, reason, doc, made_by, by_name, proof`

func scanRelease(r scanner) (ReleaseRow, error) {
	var (
		row               ReleaseRow
		created, received string
		doc, proof        string
		status, reason    string // the columns stay; always "accepted" and ""
	)
	if err := r.Scan(&row.Product, &row.Number, &row.Revision, &row.Digest, &row.Subject,
		&created, &received, &status, &reason, &doc, &row.MadeBy, &row.By, &proof); err != nil {
		return ReleaseRow{}, err
	}
	var err error
	if row.Created, err = time.Parse(timeFormat, created); err != nil {
		return ReleaseRow{}, fmt.Errorf("release %s %d: created: %w", row.Product, row.Number, err)
	}
	if row.Received, err = time.Parse(timeFormat, received); err != nil {
		return ReleaseRow{}, fmt.Errorf("release %s %d: received: %w", row.Product, row.Number, err)
	}
	if proof != "" {
		row.Proof = &Proof{}
		if err := json.Unmarshal([]byte(proof), row.Proof); err != nil {
			return ReleaseRow{}, fmt.Errorf("read release proof: %w", err)
		}
	}
	row.Doc = []byte(doc)
	return row, nil
}

// AddRelease stores an accepted release under the next number of its
// product, recording how it came to be (madeBy) and by which token (by;
// empty for the master's own). The same digest again returns the existing
// row and added=false.
func (s *Store) AddRelease(rel *release.Release, doc []byte, madeBy, by string) (row ReleaseRow, added bool, err error) {
	return s.addRelease(rel, doc, madeBy, by, nil, false)
}

// AddProvenRelease writes the registry proof and document in one transaction.
func (s *Store) AddProvenRelease(rel *release.Release, doc []byte, madeBy, by string, proof *Proof) (row ReleaseRow, added bool, err error) {
	return s.addRelease(rel, doc, madeBy, by, proof, true)
}

var ErrProofRequired = errors.New("release push cannot supply a verified deploy-config")

func (s *Store) addRelease(rel *release.Release, doc []byte, madeBy, by string, proof *Proof, guarded bool) (row ReleaseRow, added bool, err error) {
	digest := rel.Digest()
	tx, err := s.db.Begin()
	if err != nil {
		return ReleaseRow{}, false, fmt.Errorf("store the release of %s: %w", rel.Product, err)
	}
	defer func() { _ = tx.Rollback() }()
	if guarded && proof == nil {
		var proven bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM releases WHERE product=? AND proof <> '')", rel.Product).Scan(&proven); err != nil {
			return row, false, err
		}
		if proven {
			return row, false, ErrProofRequired
		}
	}
	if proof != nil {
		if rel.Description == nil || madeBy == MadeByPush {
			return row, false, errors.New("invalid source of deploy-config proof")
		}
		for ref, a := range rel.Artifacts {
			d := proof.Digests[ref]
			if d == "" {
				return row, false, fmt.Errorf("missing digest for %s", ref)
			}
			_, err := tx.Exec("INSERT OR IGNORE INTO proven_tags(product,ref,version,digest) VALUES (?,?,?,?)", rel.Product, ref, a.Version, d)
			if err != nil {
				return row, false, err
			}
			if changed, err := tagChanged(tx, rel.Product, ref, a.Version, d); err != nil {
				return row, false, err
			} else if changed {
				return row, false, fmt.Errorf("%s:%s changed digest", ref, a.Version)
			}
		}
		copyProof := *proof
		copyProof.Version = rel.Description.Version
		proof = &copyProof
		prior, e := scanRelease(tx.QueryRow(`SELECT `+releaseColumns+` FROM releases WHERE product=? AND proof <> '' AND json_extract(proof,'$.version')=?`, rel.Product, proof.Version))
		if e == nil {
			if prior.Proof.DescriptionDigest != proof.DescriptionDigest {
				return row, false, fmt.Errorf("deploy-config %s changed digest", proof.Version)
			}
			return prior, false, nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return row, false, e
		}
	}
	existing, err := scanRelease(tx.QueryRow(`SELECT `+releaseColumns+` FROM releases WHERE product = ? AND digest = ? AND status = ?`,
		rel.Product, digest, releaseAccepted))
	if err == nil {
		if proof != nil && existing.Proof == nil {
			return row, false, errors.New("an unverified copy of this release already exists")
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ReleaseRow{}, false, fmt.Errorf("look up the release of %s: %w", rel.Product, err)
	}
	row = ReleaseRow{
		Product: rel.Product, Revision: rel.Revision, Digest: digest, Subject: rel.Subject,
		Created: rel.Created.UTC(), Received: s.now().UTC().Truncate(time.Second),
		Doc: doc, Proof: proof, MadeBy: madeBy, By: by,
	}
	if row.Number, err = insertRelease(tx, row); err != nil {
		return ReleaseRow{}, false, fmt.Errorf("store the release of %s: %w", rel.Product, err)
	}
	if err := tx.Commit(); err != nil {
		return ReleaseRow{}, false, fmt.Errorf("store the release of %s: %w", rel.Product, err)
	}
	return row, true, nil
}

// insertRelease numbers and inserts a row inside a transaction that holds
// the write lock, and returns the number.
func insertRelease(tx *sql.Tx, row ReleaseRow) (int, error) {
	var n int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(number), 0) + 1 FROM releases WHERE product = ?`, row.Product).Scan(&n); err != nil {
		return 0, err
	}
	var raw []byte
	if row.Proof != nil {
		var err error
		raw, err = json.Marshal(row.Proof)
		if err != nil {
			return 0, err
		}
	}
	_, err := tx.Exec(`INSERT INTO releases(`+releaseColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.Product, n, row.Revision, row.Digest, row.Subject, row.Created.UTC().Format(timeFormat),
		row.Received.UTC().Format(timeFormat), releaseAccepted, "", string(row.Doc), row.MadeBy, row.By, string(raw))
	return n, err
}

func (s *Store) oneRelease(what, query string, args ...any) (*ReleaseRow, error) {
	row, err := scanRelease(s.db.QueryRow(query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return &row, nil
}

// Release returns one release; nil, nil when absent.
func (s *Store) Release(product string, number int) (*ReleaseRow, error) {
	return s.oneRelease(fmt.Sprintf("release %s %d", product, number),
		`SELECT `+releaseColumns+` FROM releases WHERE product = ? AND number = ?`, product, number)
}

// LatestRelease returns the last accepted release; nil, nil when there is none.
func (s *Store) LatestRelease(product string) (*ReleaseRow, error) {
	return s.oneRelease("the latest release of "+product,
		`SELECT `+releaseColumns+` FROM releases WHERE product = ? AND status = ? ORDER BY number DESC LIMIT 1`,
		product, releaseAccepted)
}

// Releases lists the releases of a product, newest first. A limit of 0 or less means no limit.
func (s *Store) Releases(product string, limit int) ([]ReleaseRow, error) {
	rows, err := s.db.Query(`SELECT `+releaseColumns+` FROM releases WHERE product = ? ORDER BY number DESC LIMIT ?`,
		product, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list the releases of %s: %w", product, err)
	}
	defer func() { _ = rows.Close() }()
	var out []ReleaseRow
	for rows.Next() {
		row, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// pairListQuery completes a listing query, head ("SELECT ... FROM t"), for
// a product and environment, either of which may be empty (all): only the
// conditions given are written, so that SQLite uses the index of the pair
// (an "? = ” OR" in the query would make it read the whole table). The
// rows are newest first, at most limit (0 or less: all).
func pairListQuery(head, product, environment string, limit int) (string, []any) {
	var conds []string
	var args []any
	if product != "" {
		conds, args = append(conds, "product = ?"), append(args, product)
	}
	if environment != "" {
		conds, args = append(conds, "environment = ?"), append(args, environment)
	}
	q := head
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	return q + " ORDER BY id DESC LIMIT ?", append(args, sqlLimit(limit))
}

// sqlLimit turns a limit of 0 or less into SQLite's "no limit", -1.
func sqlLimit(limit int) int {
	if limit <= 0 {
		return -1
	}
	return limit
}

// LatestProvenRelease selects the newest verified description up to through (zero for no ceiling).
func (s *Store) LatestProvenRelease(product string, through int) (*ReleaseRow, error) {
	return s.oneRelease("the latest proven release of "+product, `SELECT `+releaseColumns+` FROM releases WHERE product=? AND proof <> '' AND (?=0 OR number<=?) ORDER BY number DESC LIMIT 1`, product, through, through)
}

func tagChanged(q interface{ QueryRow(string, ...any) *sql.Row }, product, ref, version, digest string) (bool, error) {
	var changed bool
	err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM proven_tags WHERE product=? AND ref=? AND version=? AND digest<>?)", product, ref, version, digest).Scan(&changed)
	return changed, err
}

func (s *Store) TagChanged(product, ref, version, digest string) (bool, error) {
	return tagChanged(s.db, product, ref, version, digest)
}

func (s *Store) ProvenRelease(product, version string) (*ReleaseRow, error) {
	return s.oneRelease("deploy-config "+version, `SELECT `+releaseColumns+` FROM releases WHERE product=? AND proof <> '' AND json_extract(proof,'$.version')=?`, product, version)
}
