package home

import (
	"os"
	"sort"
	"strings"
	"time"
)

// Outbox is outbox/<taskID>.json: a message from the local agent held for
// review before it goes to the peer.
type Outbox struct {
	TaskID    string    `json:"taskId"`
	ThreadID  string    `json:"threadId"`
	Body      string    `json:"body"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"createdAt"`
}

func outboxElem(taskID string) ([]string, error) {
	e, err := draftElem(taskID)
	if err != nil {
		return nil, err
	}
	e[0] = "outbox"
	return e, nil
}

func (h Home) SaveOutbox(o Outbox) error {
	e, err := outboxElem(o.TaskID)
	if err != nil {
		return err
	}
	return h.writeJSON(o, e...)
}

// LoadOutbox returns an error satisfying errors.Is(err, os.ErrNotExist) when absent.
func (h Home) LoadOutbox(taskID string) (Outbox, error) {
	e, err := outboxElem(taskID)
	if err != nil {
		return Outbox{}, err
	}
	var o Outbox
	if err := h.readJSON(&o, e...); err != nil {
		return Outbox{}, err
	}
	return o, nil
}

// DeleteOutbox is idempotent.
func (h Home) DeleteOutbox(taskID string) error {
	e, err := outboxElem(taskID)
	if err != nil {
		return err
	}
	if err := os.Remove(h.path(e...)); err != nil && !isNotExist(err) {
		return err
	}
	return nil
}

// ListOutbox returns all queued messages, oldest first.
func (h Home) ListOutbox() ([]Outbox, error) {
	ents, err := os.ReadDir(h.path("outbox"))
	if isNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Outbox
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		o, err := h.LoadOutbox(strings.TrimSuffix(name, ".json"))
		if err != nil {
			if isNotExist(err) {
				continue
			}
			return nil, err
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
