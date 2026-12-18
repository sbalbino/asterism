package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/seal"
)

const cannotDecrypt = "[cannot decrypt]"

// open decrypts text when it is armored; ok reports whether it was.
func (s *Session) open(text string) (plain string, armored bool) {
	if !strings.HasPrefix(text, domain.ArmorPrefix) {
		return text, false
	}
	p, err := seal.Decrypt(text, s.Ident)
	if err != nil {
		return cannotDecrypt, true
	}
	return p, true
}

func (s *Session) openThread(t client.Thread) client.Thread {
	if t.Kind == domain.Direct {
		t.Title, t.Encrypted = s.open(t.Title)
	}
	return t
}

func (s *Session) openMessage(kind domain.ThreadKind, m client.Message) client.Message {
	if kind == domain.Direct {
		m.Body, m.Encrypted = s.open(m.Body)
	}
	return m
}

// sealFor encrypts plain for the other participant and for me, so that the
// sender can read their own history.
func (s *Session) sealFor(peerKey, plain string, limit int) (string, error) {
	out, err := seal.Encrypt(plain, peerKey, s.Ident.Recipient().String())
	if err != nil {
		return "", err
	}
	if len(out) > limit {
		return "", errors.New("too large after encryption")
	}
	return out, nil
}

// peer returns the other participant of a direct thread.
func (s *Session) peer(t client.Thread) string {
	if t.Creator == s.ID.Name {
		return t.Recipient
	}
	return t.Creator
}

// sealBody prepares a body for thread t: encrypted when it is direct.
func (s *Session) sealBody(ctx context.Context, t client.Thread, body string) (string, error) {
	if err := domain.Body(body); err != nil {
		return "", err
	}
	if t.Kind != domain.Direct {
		return body, nil
	}
	a, err := s.API.Agent(ctx, s.peer(t))
	if err != nil {
		return "", fmt.Errorf("look up %s: %w", s.peer(t), err)
	}
	return s.sealFor(a.PublicKey, body, domain.MaxBody)
}
