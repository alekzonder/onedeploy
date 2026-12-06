package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// ErrStaleSession is returned by TouchSession when the agent's session is
// not the one given: another hello replaced it, or none was given.
var ErrStaleSession = errors.New("the session is not current")

// UpsertAgent registers an agent without a session, as RegisterAgent.
func (s *Store) UpsertAgent(h api.Hello, now time.Time) error {
	return s.RegisterAgent(h, "", now)
}

// RegisterAgent registers an agent or replaces what it said about itself,
// with its instance and the session of this hello. The time of
// registration and the disabled flag of an existing agent stay.
func (s *Store) RegisterAgent(h api.Hello, session string, now time.Time) error {
	serves, err := marshalJSON(nonNilPairs(h.Serves))
	if err != nil {
		return err
	}
	labels, err := marshalJSON(nonNilLabels(h.Labels))
	if err != nil {
		return err
	}
	mods, err := marshalJSON(h.Modules)
	if err != nil {
		return err
	}
	if h.Modules == nil {
		mods = "[]"
	}
	ts := formatTimeFine(now)
	_, err = s.db.Exec(`INSERT INTO agents(name, version, serves, labels, modules, registered, last_seen, instance, session)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET version = excluded.version, serves = excluded.serves, labels = excluded.labels,
		modules = excluded.modules, last_seen = excluded.last_seen, instance = excluded.instance, session = excluded.session`,
		h.Name, h.Version, serves, labels, mods, ts, ts, h.Instance, session)
	if err != nil {
		return fmt.Errorf("register the agent %s: %w", h.Name, err)
	}
	return nil
}

func nonNilPairs(p []api.Pair) []api.Pair {
	if p == nil {
		return []api.Pair{}
	}
	return p
}

func nonNilLabels(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// TouchAgent records that the agent contacted the master at now. An unknown
// agent is ErrNotFound.
func (s *Store) TouchAgent(name string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE agents SET last_seen = ? WHERE name = ?`, formatTimeFine(now), name)
	if err != nil {
		return fmt.Errorf("touch the agent %s: %w", name, err)
	}
	return affected(res, "agent "+name)
}

// TouchSession records that the agent called at now with the session.
// An unknown agent is ErrNotFound; a session that is not the agent's
// current one (or empty) is ErrStaleSession, and nothing is recorded.
func (s *Store) TouchSession(name, session string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE agents SET last_seen = ? WHERE name = ? AND session = ? AND session != ''`,
		formatTimeFine(now), name, session)
	if err != nil {
		return fmt.Errorf("touch the agent %s: %w", name, err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if _, err := s.AgentSession(name); err != nil {
		return err
	}
	return fmt.Errorf("agent %s: %w", name, ErrStaleSession)
}

// AgentSessionRow is the instance and session of an agent's last accepted
// hello, and when it was last seen.
type AgentSessionRow struct {
	Instance string
	Session  string
	LastSeen time.Time
}

// AgentSession returns the session of an agent. An unknown agent is
// ErrNotFound.
func (s *Store) AgentSession(name string) (*AgentSessionRow, error) {
	var (
		r    AgentSessionRow
		seen string
	)
	err := s.db.QueryRow(`SELECT instance, session, last_seen FROM agents WHERE name = ?`, name).Scan(&r.Instance, &r.Session, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("agent %s: %w", name, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read the agent %s: %w", name, err)
	}
	if r.LastSeen, err = time.Parse(timeFormat, seen); err != nil {
		return nil, fmt.Errorf("agent %s: last_seen: %w", name, err)
	}
	return &r, nil
}

const agentColumns = `name, version, serves, labels, modules, registered, last_seen, disabled`

func scanAgent(r scanner) (api.Agent, error) {
	var (
		a                               api.Agent
		serves, labels, mods, reg, seen string
		disabled                        int
	)
	if err := r.Scan(&a.Name, &a.Version, &serves, &labels, &mods, &reg, &seen, &disabled); err != nil {
		return api.Agent{}, err
	}
	if err := decodeAgent(&a, serves, labels, mods, reg, seen); err != nil {
		return api.Agent{}, err
	}
	a.Disabled = disabled != 0
	return a, nil
}

// Agents lists the agents by name. Online is left false: the server fills it.
func (s *Store) Agents() ([]api.Agent, error) {
	rows, err := s.db.Query(`SELECT ` + agentColumns + ` FROM agents ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list the agents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []api.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Agent returns one agent. Online is left false. An unknown agent is
// ErrNotFound.
func (s *Store) Agent(name string) (*api.Agent, error) {
	a, err := scanAgent(s.db.QueryRow(`SELECT `+agentColumns+` FROM agents WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("agent %s: %w", name, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read the agent %s: %w", name, err)
	}
	return &a, nil
}

func decodeAgent(a *api.Agent, serves, labels, mods, reg, seen string) error {
	what := "agent " + a.Name
	if err := json.Unmarshal([]byte(serves), &a.Serves); err != nil {
		return fmt.Errorf("%s: serves: %w", what, err)
	}
	if err := json.Unmarshal([]byte(labels), &a.Labels); err != nil {
		return fmt.Errorf("%s: labels: %w", what, err)
	}
	if err := json.Unmarshal([]byte(mods), &a.Modules); err != nil {
		return fmt.Errorf("%s: modules: %w", what, err)
	}
	var err error
	if a.Registered, err = time.Parse(timeFormat, reg); err != nil {
		return fmt.Errorf("%s: registered: %w", what, err)
	}
	if a.LastSeen, err = time.Parse(timeFormat, seen); err != nil {
		return fmt.Errorf("%s: last_seen: %w", what, err)
	}
	return nil
}

// SetAgentDisabled disables or enables an agent. An unknown agent is
// ErrNotFound.
func (s *Store) SetAgentDisabled(name string, disabled bool) error {
	v := 0
	if disabled {
		v = 1
	}
	res, err := s.db.Exec(`UPDATE agents SET disabled = ? WHERE name = ?`, v, name)
	if err != nil {
		return fmt.Errorf("update the agent %s: %w", name, err)
	}
	return affected(res, "agent "+name)
}

// DeleteAgent deletes an agent with its services.
func (s *Store) DeleteAgent(name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("delete the agent %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM agent_services WHERE agent = ?`, name); err != nil {
		return fmt.Errorf("delete the agent %s: %w", name, err)
	}
	if _, err := tx.Exec(`DELETE FROM agents WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete the agent %s: %w", name, err)
	}
	return tx.Commit()
}

// ReplaceAgentServices replaces everything the master knows about the
// services of an agent. The agent must be registered.
func (s *Store) ReplaceAgentServices(agent string, st []api.ServiceStatus) error {
	what := "store the services of agent " + agent
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM agent_services WHERE agent = ?`, agent); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	for _, x := range st {
		released, err := marshalJSON(x.Released)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		status, err := marshalJSON(x.Status)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if _, err := tx.Exec(`INSERT INTO agent_services(agent, product, environment, service, slot, module, released, status, status_error, updated)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			agent, x.Product, x.Environment, x.Service, x.Slot, x.Module, released, status, x.StatusError, formatTime(x.At)); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return tx.Commit()
}

// AgentServices returns what the agents report about one pair, by agent name.
func (s *Store) AgentServices(product, environment string) (map[string][]api.ServiceStatus, error) {
	rows, err := s.db.Query(`SELECT agent, service, slot, module, released, status, status_error, updated FROM agent_services
		WHERE product = ? AND environment = ? ORDER BY agent, service, slot`, product, environment)
	if err != nil {
		return nil, fmt.Errorf("read the services of %s/%s: %w", product, environment, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]api.ServiceStatus{}
	for rows.Next() {
		x := api.ServiceStatus{Product: product, Environment: environment}
		var agent, released, status, updated string
		if err := rows.Scan(&agent, &x.Service, &x.Slot, &x.Module, &released, &status, &x.StatusError, &updated); err != nil {
			return nil, err
		}
		what := fmt.Sprintf("service %s of agent %s", state.UnitName(x.Service, x.Slot), agent)
		if err := json.Unmarshal([]byte(released), &x.Released); err != nil {
			return nil, fmt.Errorf("%s: released: %w", what, err)
		}
		if err := json.Unmarshal([]byte(status), &x.Status); err != nil {
			return nil, fmt.Errorf("%s: status: %w", what, err)
		}
		if x.At, err = time.Parse(timeFormat, updated); err != nil {
			return nil, fmt.Errorf("%s: updated: %w", what, err)
		}
		out[agent] = append(out[agent], x)
	}
	return out, rows.Err()
}

// NoteReleased records in the stored report of the agent that it released
// the unit: the row's module and released are set, a new row gets an empty
// status. An unknown agent stores nothing and is no error. The agent's next
// report replaces the row; until then a plan sees the release.
func (s *Store) NoteReleased(agent, product, environment, service, slot string, released *state.Service) error {
	what := fmt.Sprintf("note the release of %s on agent %s", state.UnitName(service, slot), agent)
	rel, err := marshalJSON(released)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	module := ""
	if released != nil {
		module = released.Module
	}
	_, err = s.db.Exec(`INSERT INTO agent_services(agent, product, environment, service, slot, module, released, status, status_error, updated)
		SELECT name, ?, ?, ?, ?, ?, ?, '{}', '', ? FROM agents WHERE name = ?
		ON CONFLICT(agent, product, environment, service, slot) DO UPDATE SET module = excluded.module, released = excluded.released`,
		product, environment, service, slot, module, rel, formatTime(s.now()), agent)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}
