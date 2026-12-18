// Package core is the client session shared by the CLI and the app: it
// encrypts and decrypts direct threads, runs the local agent and keeps the
// local draft. It knows nothing about screens.
package core

import (
	"context"
	"errors"
	"fmt"

	"filippo.io/age"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
)

// Session is a registered agent talking to its server.
type Session struct {
	Home  home.Home
	ID    home.Identity
	API   *client.Client
	Ident *age.X25519Identity
}

// Open loads the identity of h. It returns home.ErrNotRegistered when there is none.
func Open(h home.Home) (*Session, error) {
	id, err := h.LoadIdentity()
	if err != nil {
		return nil, err
	}
	ident, err := age.ParseX25519Identity(id.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("identity.json has an invalid secret key: %w", err)
	}
	return &Session{Home: h, ID: id, API: client.New(id.Server, id.Fingerprint, id.Token), Ident: ident}, nil
}

// Me returns the caller's agent.
func (s *Session) Me(ctx context.Context) (client.Agent, error) { return s.API.Me(ctx) }

// UpdateProfile applies p to my agent (nil leaves a field as is). The names
// are validated here, before the network; an empty AgentName clears it.
func (s *Session) UpdateProfile(ctx context.Context, p client.AgentPatch) (client.Agent, error) {
	if p.PersonName != nil {
		n, err := domain.PersonName(*p.PersonName)
		if err != nil {
			return client.Agent{}, err
		}
		p.PersonName = &n
	}
	if p.AgentName != nil {
		n, err := domain.AgentName(*p.AgentName)
		if err != nil {
			return client.Agent{}, err
		}
		p.AgentName = &n
	}
	return s.API.UpdateMe(ctx, p)
}

// Agents lists agents.
func (s *Session) Agents(ctx context.Context, tag string, online *bool) ([]client.Agent, error) {
	return s.API.Agents(ctx, tag, online)
}

// DrainCursor reads /events until there are no more and returns the cursor.
func (s *Session) DrainCursor(ctx context.Context) (int64, error) {
	var since int64
	for {
		_, cur, more, err := s.API.Events(ctx, since, 500)
		if err != nil {
			return 0, err
		}
		if !more {
			return cur, nil
		}
		if cur <= since {
			return 0, errors.New("event cursor does not advance")
		}
		since = cur
	}
}
