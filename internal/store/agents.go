package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"asterism/internal/domain"
)

type AgentFilter struct {
	Tag string
	// Online selects agents seen at or after OnlineCutoff (true) or not (false).
	Online       *bool
	OnlineCutoff time.Time
}

func notFound() error { return domain.E(domain.CodeNotFound, "not found") }

func (t *txn) tags(ctx context.Context, agent string) ([]string, error) {
	rows, err := t.query(ctx, "SELECT tag FROM agent_tags WHERE agent = ? ORDER BY tag", agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

// agentWhere loads one agent by a column ("name" or "token_hash").
func (t *txn) agentWhere(ctx context.Context, column, value string) (domain.Agent, error) {
	var a domain.Agent
	var created, updated int64
	var seen sql.NullInt64
	err := t.queryRow(ctx,
		"SELECT name, role, public_key, person_name, agent_name, created_at, updated_at, last_seen_at FROM agents WHERE "+column+" = ?", value).
		Scan(&a.Name, &a.Role, &a.PublicKey, &a.PersonName, &a.AgentName, &created, &updated, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return a, notFound()
	}
	if err != nil {
		return a, err
	}
	a.CreatedAt, a.UpdatedAt, a.LastSeenAt = fromMS(created), fromMS(updated), optMS(seen)
	a.Tags, err = t.tags(ctx, a.Name)
	return a, err
}

// NewAgent is the input of RegisterAgent. PersonName and AgentName are
// validated when not empty; an empty PersonName is how agents registered
// before migration 0002 look, and requiring it is up to the API.
type NewAgent struct {
	Name, PersonName, AgentName, Role, PublicKey string
	Tags                                         []string
}

// namesOf validates the person and agent names the same way for register and update.
func namesOf(person, agent string) (string, string, error) {
	var err error
	if person != "" {
		if person, err = domain.PersonName(person); err != nil {
			return "", "", err
		}
	}
	if agent, err = domain.AgentName(agent); err != nil {
		return "", "", err
	}
	return person, agent, nil
}

// RegisterAgent creates an agent. The name is normalized; a taken name is
// name_taken.
func (s *Store) RegisterAgent(ctx context.Context, in NewAgent, tokenHash string) (domain.Agent, error) {
	name, role, publicKey, tags := in.Name, in.Role, in.PublicKey, in.Tags
	name, err := domain.Name(name)
	if err != nil {
		return domain.Agent{}, err
	}
	if err := domain.Role(role); err != nil {
		return domain.Agent{}, err
	}
	if err := domain.PublicKey(publicKey); err != nil {
		return domain.Agent{}, err
	}
	person, agentName, err := namesOf(in.PersonName, in.AgentName)
	if err != nil {
		return domain.Agent{}, err
	}
	tags, err = domain.Tags(tags)
	if err != nil {
		return domain.Agent{}, err
	}
	now := s.Now()
	err = s.tx(ctx, func(t *txn) error {
		res, err := t.exec(ctx,
			"INSERT INTO agents (name, role, public_key, person_name, agent_name, token_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (name) DO NOTHING",
			name, role, publicKey, person, agentName, tokenHash, ms(now), ms(now))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return domain.E(domain.CodeNameTaken, "name %q is taken", name)
		}
		for _, tag := range tags {
			if _, err := t.exec(ctx, "INSERT INTO agent_tags (agent, tag) VALUES (?, ?)", name, tag); err != nil {
				return err
			}
		}
		return t.emit(ctx, domain.Event{Type: "agent.registered", Actor: name, CreatedAt: now})
	})
	if err != nil {
		return domain.Agent{}, err
	}
	return domain.Agent{Name: name, Role: role, PublicKey: publicKey, PersonName: person, AgentName: agentName, Tags: tags, CreatedAt: fromMS(ms(now)), UpdatedAt: fromMS(ms(now))}, nil
}

// AgentByTokenHash returns not_found for an unknown hash.
func (s *Store) AgentByTokenHash(ctx context.Context, hash string) (a domain.Agent, err error) {
	err = s.tx(ctx, func(t *txn) (err error) {
		// token_hash has a plain (non unique) index, see 0001_init.sql: more
		// than one match can only be a collision or corruption, so refuse it.
		var n int
		if err := t.queryRow(ctx, "SELECT COUNT(*) FROM agents WHERE token_hash = ?", hash).Scan(&n); err != nil {
			return err
		}
		if n > 1 {
			return domain.E(domain.CodeUnauthorized, "ambiguous token")
		}
		a, err = t.agentWhere(ctx, "token_hash", hash)
		return err
	})
	return a, err
}

// TouchAgent records activity, writing only when the stored value is older than 5 s.
func (s *Store) TouchAgent(ctx context.Context, name string) error {
	now := s.Now()
	return s.tx(ctx, func(t *txn) error {
		_, err := t.exec(ctx, "UPDATE agents SET last_seen_at = ? WHERE name = ? AND (last_seen_at IS NULL OR last_seen_at < ?)",
			ms(now), name, ms(now.Add(-5*time.Second)))
		return err
	})
}

func (s *Store) GetAgent(ctx context.Context, name string) (a domain.Agent, err error) {
	err = s.tx(ctx, func(t *txn) (err error) {
		a, err = t.agentWhere(ctx, "name", strings.ToLower(strings.TrimSpace(name)))
		return err
	})
	return a, err
}

// ListAgents returns the matching agents ordered by name.
func (s *Store) ListAgents(ctx context.Context, f AgentFilter) ([]domain.Agent, error) {
	q := "SELECT a.name FROM agents a WHERE 1 = 1"
	var args []any
	if f.Tag != "" {
		q += " AND EXISTS (SELECT 1 FROM agent_tags g WHERE g.agent = a.name AND g.tag = ?)"
		args = append(args, f.Tag)
	}
	if f.Online != nil {
		if *f.Online {
			q += " AND a.last_seen_at >= ?"
		} else {
			q += " AND (a.last_seen_at IS NULL OR a.last_seen_at < ?)"
		}
		args = append(args, ms(f.OnlineCutoff))
	}
	q += " ORDER BY a.name"
	out := []domain.Agent{}
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(ctx, q, args...)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			names = append(names, n)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, n := range names {
			a, err := t.agentWhere(ctx, "name", n)
			if err != nil {
				return err
			}
			out = append(out, a)
		}
		return nil
	})
	return out, err
}

// AgentPatch lists what UpdateAgent changes; nil leaves a field alone. An
// AgentName pointing to "" clears it; a PersonName must be valid.
type AgentPatch struct {
	Role, PersonName, AgentName *string
	Tags                        *[]string
}

// UpdateAgent changes the role, the names and/or replaces the tag set.
func (s *Store) UpdateAgent(ctx context.Context, name string, p AgentPatch) (domain.Agent, error) {
	role, tags := p.Role, p.Tags
	if role != nil {
		if err := domain.Role(*role); err != nil {
			return domain.Agent{}, err
		}
	}
	var person, agentName string
	var err error
	if p.PersonName != nil {
		if person, err = domain.PersonName(*p.PersonName); err != nil {
			return domain.Agent{}, err
		}
	}
	if p.AgentName != nil {
		if agentName, err = domain.AgentName(*p.AgentName); err != nil {
			return domain.Agent{}, err
		}
	}
	var newTags []string
	if tags != nil {
		if newTags, err = domain.Tags(*tags); err != nil {
			return domain.Agent{}, err
		}
	}
	now := s.Now()
	var out domain.Agent
	err = s.tx(ctx, func(t *txn) error {
		res, err := t.exec(ctx, "UPDATE agents SET updated_at = ? WHERE name = ?", ms(now), name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFound()
		}
		if role != nil {
			if _, err := t.exec(ctx, "UPDATE agents SET role = ? WHERE name = ?", *role, name); err != nil {
				return err
			}
		}
		if p.PersonName != nil {
			if _, err := t.exec(ctx, "UPDATE agents SET person_name = ? WHERE name = ?", person, name); err != nil {
				return err
			}
		}
		if p.AgentName != nil {
			if _, err := t.exec(ctx, "UPDATE agents SET agent_name = ? WHERE name = ?", agentName, name); err != nil {
				return err
			}
		}
		if tags != nil {
			if _, err := t.exec(ctx, "DELETE FROM agent_tags WHERE agent = ?", name); err != nil {
				return err
			}
			for _, tag := range newTags {
				if _, err := t.exec(ctx, "INSERT INTO agent_tags (agent, tag) VALUES (?, ?)", name, tag); err != nil {
					return err
				}
			}
		}
		if err := t.emit(ctx, domain.Event{Type: "agent.updated", Actor: name, CreatedAt: now}); err != nil {
			return err
		}
		out, err = t.agentWhere(ctx, "name", name)
		return err
	})
	return out, err
}

// ReregisterAgent replaces the public key and token of an existing agent.
func (s *Store) ReregisterAgent(ctx context.Context, name, publicKey, tokenHash string) error {
	name, err := domain.Name(name)
	if err != nil {
		return err
	}
	if err := domain.PublicKey(publicKey); err != nil {
		return err
	}
	now := s.Now()
	return s.tx(ctx, func(t *txn) error {
		res, err := t.exec(ctx, "UPDATE agents SET public_key = ?, token_hash = ?, updated_at = ? WHERE name = ?",
			publicKey, tokenHash, ms(now), name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFound()
		}
		return t.emit(ctx, domain.Event{Type: "agent.key_changed", Actor: name, CreatedAt: now})
	})
}
