package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// TokenKind says what a token may do.
type TokenKind string

// The kinds of tokens.
const (
	KindUser      TokenKind = "user"
	KindAgent     TokenKind = "agent"
	KindPublisher TokenKind = "publisher"
)

// WithArticle is the kind with its indefinite article: "an agent", "a
// user", "a publisher".
func (k TokenKind) WithArticle() string {
	if k == KindAgent {
		return "an " + string(k)
	}
	return "a " + string(k)
}

// Token is a row of tokens. The plain text is never stored; Hash is not
// exposed either.
type Token struct {
	ID      int64
	Kind    TokenKind
	Name    string     // user name, agent name, or product for a publisher
	Pairs   []api.Pair // agent: the pairs it may serve
	Created time.Time
	Revoked *time.Time
}

const timeFormat = time.RFC3339

func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// CreateToken stores a new token and returns its plain text, the only time
// it exists.
func (s *Store) CreateToken(kind TokenKind, name string, pairs []api.Pair) (string, Token, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", Token{}, fmt.Errorf("generate a token: %w", err)
	}
	plain := "od_" + hex.EncodeToString(b[:])
	if pairs == nil {
		pairs = []api.Pair{}
	}
	pj, err := json.Marshal(pairs)
	if err != nil {
		return "", Token{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.Begin()
	if err != nil {
		return "", Token{}, fmt.Errorf("create the token %s %q: %w", kind, name, err)
	}
	defer func() { _ = tx.Rollback() }()
	var taken int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM tokens WHERE kind = ? AND name = ? AND revoked IS NULL`,
		string(kind), name).Scan(&taken); err != nil {
		return "", Token{}, fmt.Errorf("create the token %s %q: %w", kind, name, err)
	}
	if taken > 0 {
		return "", Token{}, fmt.Errorf("%s token named %q already exists; revoke it first", kind.WithArticle(), name)
	}
	res, err := tx.Exec(`INSERT INTO tokens(kind, name, hash, pairs, created) VALUES (?, ?, ?, ?, ?)`,
		string(kind), name, hashToken(plain), string(pj), now.Format(timeFormat))
	if err != nil {
		return "", Token{}, fmt.Errorf("create the token %s %q: %w", kind, name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", Token{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", Token{}, fmt.Errorf("create the token %s %q: %w", kind, name, err)
	}
	return plain, Token{ID: id, Kind: kind, Name: name, Pairs: pairs, Created: now}, nil
}

const tokenColumns = `id, kind, name, pairs, created, revoked`

type scanner interface{ Scan(dest ...any) error }

func scanToken(r scanner) (Token, error) {
	var (
		t       Token
		kind    string
		pairs   string
		created string
		revoked sql.NullString
	)
	if err := r.Scan(&t.ID, &kind, &t.Name, &pairs, &created, &revoked); err != nil {
		return Token{}, err
	}
	t.Kind = TokenKind(kind)
	if err := json.Unmarshal([]byte(pairs), &t.Pairs); err != nil {
		return Token{}, fmt.Errorf("token %d: pairs: %w", t.ID, err)
	}
	var err error
	if t.Created, err = time.Parse(timeFormat, created); err != nil {
		return Token{}, fmt.Errorf("token %d: created: %w", t.ID, err)
	}
	if revoked.Valid {
		rt, err := time.Parse(timeFormat, revoked.String)
		if err != nil {
			return Token{}, fmt.Errorf("token %d: revoked: %w", t.ID, err)
		}
		t.Revoked = &rt
	}
	return t, nil
}

// LookupToken finds a token by its plain text. It returns nil, nil when the
// token is unknown or revoked.
func (s *Store) LookupToken(plain string) (*Token, error) {
	row := s.db.QueryRow(`SELECT `+tokenColumns+` FROM tokens WHERE hash = ? AND revoked IS NULL`, hashToken(plain))
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListTokens returns every token, revoked ones included, oldest first.
func (s *Store) ListTokens() ([]Token, error) {
	rows, err := s.db.Query(`SELECT ` + tokenColumns + ` FROM tokens ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Token
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken revokes a token. For an agent token it also deletes the agent
// of that name and its services. An unknown or already revoked id is an error.
func (s *Store) RevokeToken(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var kind, name string
	err = tx.QueryRow(`SELECT kind, name FROM tokens WHERE id = ? AND revoked IS NULL`, id).Scan(&kind, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("token %d: unknown or already revoked", id)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tokens SET revoked = ? WHERE id = ?`, s.now().UTC().Format(timeFormat), id); err != nil {
		return err
	}
	if TokenKind(kind) == KindAgent {
		if _, err := tx.Exec(`DELETE FROM agent_services WHERE agent = ?`, name); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM agents WHERE name = ?`, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}
