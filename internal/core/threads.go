package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
)

// Threads lists threads with decrypted titles.
func (s *Session) Threads(ctx context.Context, limit int) ([]client.Thread, error) {
	ts, err := s.API.Threads(ctx, limit)
	if err != nil {
		return nil, err
	}
	for i := range ts {
		ts[i] = s.openThread(ts[i])
	}
	return ts, nil
}

// ThreadView is a thread with everything decrypted.
type ThreadView struct {
	Thread   client.Thread
	Messages []client.Message
	Tasks    []client.Task
}

// Thread reads a thread and decrypts title and bodies.
func (s *Session) Thread(ctx context.Context, id string) (ThreadView, error) {
	t, ms, ts, err := s.API.Thread(ctx, id)
	if err != nil {
		return ThreadView{}, err
	}
	for i := range ms {
		ms[i] = s.openMessage(t.Kind, ms[i])
	}
	return ThreadView{Thread: s.openThread(t), Messages: ms, Tasks: ts}, nil
}

// NewThread describes a thread to open: To (a direct thread) or Tag (a group).
type NewThread struct {
	To, Tag, Title, Body string
	// Mode is the requester's mode for the request ("" = manual).
	Mode domain.Mode
	TTL  time.Duration
	// Via records how the request left the client ("" = not told); the app
	// sends domain.Person for a request the person wrote themselves.
	Via domain.Via
}

// NewThread opens a thread; direct ones are encrypted for both participants.
func (s *Session) NewThread(ctx context.Context, in NewThread) (client.Thread, *client.Message, *client.Task, error) {
	if (in.To == "") == (in.Tag == "") {
		return client.Thread{}, nil, nil, errors.New("give exactly one of a person or a tag")
	}
	if err := domain.Title(in.Title); err != nil {
		return client.Thread{}, nil, nil, err
	}
	if in.Body != "" {
		if err := domain.Body(in.Body); err != nil {
			return client.Thread{}, nil, nil, err
		}
	}
	if in.Mode != "" && !in.Mode.Valid() {
		return client.Thread{}, nil, nil, fmt.Errorf("invalid mode %q", in.Mode)
	}
	if in.Via != "" && !in.Via.Valid() {
		return client.Thread{}, nil, nil, fmt.Errorf("invalid via %q", in.Via)
	}
	req := client.NewThreadIn{Kind: domain.Group, Tag: in.Tag, Title: in.Title}
	title, body := in.Title, in.Body
	if in.To != "" {
		to, err := domain.Name(in.To)
		if err != nil {
			return client.Thread{}, nil, nil, err
		}
		if to == s.ID.Name {
			return client.Thread{}, nil, nil, errors.New("cannot open a direct thread with yourself")
		}
		a, err := s.API.Agent(ctx, to)
		if err != nil {
			return client.Thread{}, nil, nil, err
		}
		if title, err = s.sealFor(a.PublicKey, in.Title, domain.MaxTitle); err != nil {
			return client.Thread{}, nil, nil, err
		}
		if body != "" {
			if body, err = s.sealFor(a.PublicKey, in.Body, domain.MaxBody); err != nil {
				return client.Thread{}, nil, nil, err
			}
		}
		req.Kind, req.Recipient = domain.Direct, to
	}
	req.Title = title
	if body != "" {
		req.Message = &client.MessageIn{Kind: domain.Request, Body: body, Mode: in.Mode, Via: in.Via, TTLSeconds: int64(in.TTL / time.Second)}
	}
	t, m, task, err := s.API.CreateThread(ctx, req)
	if err != nil {
		return client.Thread{}, nil, nil, err
	}
	t = s.openThread(t)
	if m != nil {
		om := s.openMessage(t.Kind, *m)
		m = &om
	}
	return t, m, task, nil
}

// Continue posts a new request in an existing thread, which creates a new task
// there. The body is encrypted when the thread is direct, as in NewThread; in a
// group it goes as is. Only Body, Mode, TTL and Via of in count; TTL 0 means
// the server default.
func (s *Session) Continue(ctx context.Context, threadID string, in NewThread) (client.Thread, client.Message, *client.Task, error) {
	t, _, _, err := s.API.Thread(ctx, threadID)
	if err != nil {
		return client.Thread{}, client.Message{}, nil, err
	}
	body, err := s.sealBody(ctx, t, in.Body)
	if err != nil {
		return client.Thread{}, client.Message{}, nil, err
	}
	m, task, err := s.API.PostMessage(ctx, threadID, client.MessageIn{Kind: domain.Request, Body: body, Mode: in.Mode, Via: in.Via, TTLSeconds: int64(in.TTL / time.Second)})
	if err != nil {
		return client.Thread{}, client.Message{}, nil, err
	}
	return s.openThread(t), s.openMessage(t.Kind, m), task, nil
}

// Release gives up the responsibility for a group thread.
func (s *Session) Release(ctx context.Context, threadID string) error {
	_, err := s.API.Release(ctx, threadID)
	return err
}

// Archive archives a thread for me only; it comes back when something new happens in it.
func (s *Session) Archive(ctx context.Context, threadID string) error {
	_, err := s.API.Archive(ctx, threadID)
	return err
}

// Unarchive brings an archived thread back to my list.
func (s *Session) Unarchive(ctx context.Context, threadID string) error {
	_, err := s.API.Unarchive(ctx, threadID)
	return err
}
