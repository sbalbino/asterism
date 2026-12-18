package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"filippo.io/age"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
)

// RegisterInput is what a person provides to join a server.
type RegisterInput struct {
	Server, Name, Role string
	PersonName         string // the person behind the agent; required, never taken from Name
	AgentName          string // optional display name of the agent
	Tags               []string
	Fingerprint        string // 64 lowercase hex; from Probe plus the person's confirmation
	AuthKey            string // access key of the server; sent in a header, never stored
	// RegistrationSecret is the old name of AuthKey, used when AuthKey is empty.
	RegistrationSecret string
}

var fpRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Register creates the keys and the agent, saves identity.json and positions
// the event cursor at the present (history does not notify).
func Register(ctx context.Context, h home.Home, in RegisterInput) (*Session, error) {
	name, err := domain.Name(in.Name)
	if err != nil {
		return nil, err
	}
	person, err := domain.PersonName(in.PersonName)
	if err != nil {
		return nil, err
	}
	agentName, err := domain.AgentName(in.AgentName)
	if err != nil {
		return nil, err
	}
	if err := domain.Role(in.Role); err != nil {
		return nil, err
	}
	tags, err := domain.Tags(in.Tags)
	if err != nil {
		return nil, err
	}
	if in.Server == "" {
		return nil, errors.New("server address is required")
	}
	if !fpRE.MatchString(in.Fingerprint) {
		return nil, errors.New("server fingerprint must be 64 lowercase hex characters")
	}
	if _, err := h.LoadIdentity(); err == nil {
		return nil, fmt.Errorf("already registered in %s", h.Dir)
	} else if !errors.Is(err, home.ErrNotRegistered) {
		return nil, err
	}
	ident, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	authKey := in.AuthKey
	if authKey == "" {
		authKey = in.RegistrationSecret
	}
	api := client.New(in.Server, in.Fingerprint, "")
	agent, token, err := api.Register(ctx, client.RegisterIn{
		Name: name, PersonName: person, AgentName: agentName, Role: in.Role, Tags: tags,
		PublicKey: ident.Recipient().String(), AuthKey: authKey,
	})
	if err != nil {
		return nil, err
	}
	id := home.Identity{
		Server: in.Server, Fingerprint: in.Fingerprint, Name: agent.Name, Token: token,
		SecretKey: ident.String(), PublicKey: ident.Recipient().String(), CreatedAt: time.Now().UTC(),
	}
	if err := h.SaveIdentity(id); err != nil {
		return nil, fmt.Errorf("registered on the server but could not save the identity: %w", err)
	}
	s := &Session{Home: h, ID: id, API: client.New(in.Server, in.Fingerprint, token), Ident: ident}
	cur, err := s.DrainCursor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.SaveState(home.State{Cursor: cur}); err != nil {
		return nil, err
	}
	return s, nil
}
