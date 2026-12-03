package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// Pins returns the pinned version of each service of the pair, by service;
// empty (not nil) when there are none.
func (s *Store) Pins(product, environment string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT service, version FROM pins WHERE product = ? AND environment = ?`, product, environment)
	if err != nil {
		return nil, fmt.Errorf("read the pins of %s/%s: %w", product, environment, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var service, version string
		if err := rows.Scan(&service, &version); err != nil {
			return nil, err
		}
		out[service] = version
	}
	return out, rows.Err()
}

// SetPin pins a service of the pair to a version, replacing a pin the
// service has. Names are not validated here.
func (s *Store) SetPin(product, environment, service, version, by string) error {
	_, err := s.db.Exec(`INSERT INTO pins(product, environment, service, version, by_name, created) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(product, environment, service) DO UPDATE SET version = excluded.version, by_name = excluded.by_name, created = excluded.created`,
		product, environment, service, version, by, formatTime(s.now()))
	if err != nil {
		return fmt.Errorf("pin %s/%s/%s: %w", product, environment, service, err)
	}
	return nil
}

// DeletePin removes the pin of a service and reports whether there was one.
func (s *Store) DeletePin(product, environment, service string) (existed bool, err error) {
	res, err := s.db.Exec(`DELETE FROM pins WHERE product = ? AND environment = ? AND service = ?`, product, environment, service)
	if err != nil {
		return false, fmt.Errorf("unpin %s/%s/%s: %w", product, environment, service, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// EnvState is what the master remembers about a pair besides its desired
// revision: hold, the last verified release and the last attempt of
// automation.
type EnvState struct {
	Hold               bool
	HoldBy, HoldReason string
	VerifiedRelease    int
	AutoTargetHash     string // the target automation tried last
	AutoTargetRelease  int    // the release that target came from
	AutoOutcome        string // "" | plan-failed | deploy-failed | applied | waiting
	AutoAgents         string // fingerprint of the online agents at that attempt
	AutoNotified       bool
}

// EnvState returns the state of a pair; the zero value when nothing was
// stored for it.
func (s *Store) EnvState(product, environment string) (EnvState, error) {
	var e EnvState
	err := s.db.QueryRow(`SELECT hold, hold_by, hold_reason, verified_release, auto_target_hash, auto_target_release, auto_outcome,
		auto_agents, auto_notified FROM environments WHERE product = ? AND environment = ?`, product, environment).
		Scan(&e.Hold, &e.HoldBy, &e.HoldReason, &e.VerifiedRelease, &e.AutoTargetHash, &e.AutoTargetRelease, &e.AutoOutcome,
			&e.AutoAgents, &e.AutoNotified)
	if errors.Is(err, sql.ErrNoRows) {
		return EnvState{}, nil
	}
	if err != nil {
		return EnvState{}, fmt.Errorf("read the state of %s/%s: %w", product, environment, err)
	}
	return e, nil
}

// Hold says who put an environment on hold and why.
type Hold struct{ By, Reason string }

// setHold puts the pair on hold unless it is already (the first holder and
// reason stay), or clears hold; the row is created when absent. changed
// reports whether hold was set (or cleared) by this call.
func setHold(tx execer, product, environment string, hold bool, by, reason string) (changed bool, err error) {
	var res sql.Result
	if hold {
		res, err = tx.Exec(`INSERT INTO environments(product, environment, hold, hold_by, hold_reason) VALUES (?, ?, 1, ?, ?)
			ON CONFLICT(product, environment) DO UPDATE SET hold = 1, hold_by = excluded.hold_by, hold_reason = excluded.hold_reason
			WHERE hold = 0`, product, environment, by, reason)
	} else {
		res, err = tx.Exec(`UPDATE environments SET hold = 0, hold_by = '', hold_reason = '' WHERE product = ? AND environment = ? AND hold = 1`,
			product, environment)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// execer is what *sql.DB and *sql.Tx share.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// SetHold puts a pair on hold or takes it off. Putting on hold a pair that
// is on hold keeps the first holder and reason; taking it off clears both.
func (s *Store) SetHold(product, environment string, hold bool, by, reason string) error {
	_, err := s.ChangeHold(product, environment, hold, by, reason)
	return err
}

// ChangeHold is SetHold that reports whether the call changed anything:
// false when the pair was on hold already (hold true) or was not on hold
// (hold false).
func (s *Store) ChangeHold(product, environment string, hold bool, by, reason string) (bool, error) {
	changed, err := setHold(s.db, product, environment, hold, by, reason)
	if err != nil {
		return false, fmt.Errorf("set hold of %s/%s: %w", product, environment, err)
	}
	return changed, nil
}

// PutOnHold puts a pair on hold and returns, from the same transaction,
// who holds it and why: the given holder and reason when this call set
// the hold (set true), the first ones when the pair was on hold already.
func (s *Store) PutOnHold(product, environment, by, reason string) (holder Hold, set bool, err error) {
	what := fmt.Sprintf("put %s/%s on hold", product, environment)
	tx, err := s.db.Begin()
	if err != nil {
		return Hold{}, false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if set, err = setHold(tx, product, environment, true, by, reason); err != nil {
		return Hold{}, false, fmt.Errorf("%s: %w", what, err)
	}
	err = tx.QueryRow(`SELECT hold_by, hold_reason FROM environments WHERE product = ? AND environment = ?`, product, environment).
		Scan(&holder.By, &holder.Reason)
	if err != nil {
		return Hold{}, false, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return Hold{}, false, fmt.Errorf("%s: %w", what, err)
	}
	return holder, set, nil
}

// PinList lists the pins of the pair, by service, with who set each and
// when.
func (s *Store) PinList(product, environment string) ([]api.Pin, error) {
	rows, err := s.db.Query(`SELECT service, version, by_name, created FROM pins WHERE product = ? AND environment = ? ORDER BY service`,
		product, environment)
	if err != nil {
		return nil, fmt.Errorf("read the pins of %s/%s: %w", product, environment, err)
	}
	defer func() { _ = rows.Close() }()
	out := []api.Pin{}
	for rows.Next() {
		var (
			p       api.Pin
			created string
		)
		if err := rows.Scan(&p.Service, &p.Version, &p.By, &created); err != nil {
			return nil, err
		}
		if p.Created, err = time.Parse(timeFormat, created); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetVerifiedRelease records the last release number verified on the pair;
// a number that is not greater than the stored one changes nothing.
func (s *Store) SetVerifiedRelease(product, environment string, number int) error {
	_, err := s.db.Exec(`INSERT INTO environments(product, environment, verified_release) VALUES (?, ?, ?)
		ON CONFLICT(product, environment) DO UPDATE SET verified_release = excluded.verified_release
		WHERE excluded.verified_release > verified_release`, product, environment, number)
	if err != nil {
		return fmt.Errorf("set the verified release of %s/%s: %w", product, environment, err)
	}
	return nil
}

// VerifyRelease is SetVerifiedRelease for automation: in one statement it
// raises the verified release of the pair to number, unless the pair is
// on hold or number is not greater than the stored one. grew says whether
// it changed.
func (s *Store) VerifyRelease(product, environment string, number int) (grew bool, err error) {
	res, err := s.db.Exec(`INSERT INTO environments(product, environment, verified_release) VALUES (?, ?, ?)
		ON CONFLICT(product, environment) DO UPDATE SET verified_release = excluded.verified_release
		WHERE excluded.verified_release > verified_release AND hold = 0`, product, environment, number)
	if err != nil {
		return false, fmt.Errorf("verify release %d on %s/%s: %w", number, product, environment, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("verify release %d on %s/%s: %w", number, product, environment, err)
	}
	return n > 0 && number > 0, nil
}

// AutoAttempt is what automation did last on a pair.
type AutoAttempt struct {
	TargetHash    string // the content hash of the target
	TargetRelease int    // the release the target came from
	Outcome       string // plan-failed | deploy-failed | applied | waiting
	Agents        string // fingerprint of the online agents
	Notified      bool   // a notification about this target was sent
}

// SetAutoAttempt stores what automation did last on the pair; every value
// of the attempt is overwritten.
func (s *Store) SetAutoAttempt(product, environment string, a AutoAttempt) error {
	_, err := s.db.Exec(`INSERT INTO environments(product, environment, auto_target_hash, auto_target_release, auto_outcome, auto_agents, auto_notified)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(product, environment) DO UPDATE SET auto_target_hash = excluded.auto_target_hash,
		auto_target_release = excluded.auto_target_release, auto_outcome = excluded.auto_outcome,
		auto_agents = excluded.auto_agents, auto_notified = excluded.auto_notified`,
		product, environment, a.TargetHash, a.TargetRelease, a.Outcome, a.Agents, a.Notified)
	if err != nil {
		return fmt.Errorf("store the attempt of automation on %s/%s: %w", product, environment, err)
	}
	return nil
}
