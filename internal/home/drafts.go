package home

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Draft kinds.
const (
	DraftResponse = "response"
	DraftInput    = "context-request"
	DraftRefusal  = "refusal"
)

// Draft is drafts/<taskID>.json: the local agent's answer awaiting review.
type Draft struct {
	TaskID    string    `json:"taskId"`
	ThreadID  string    `json:"threadId"`
	Body      string    `json:"body"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	Kind      string    `json:"kind,omitempty"`
	Verdict   string    `json:"verdict,omitempty"`
	Reasons   []string  `json:"reasons,omitempty"`
	EvalModel string    `json:"evalModel,omitempty"`
	// Held: "" | "manual" | "secret" | "rounds".
	Held string `json:"held,omitempty"`
}

// draftPath rejects ids that could escape drafts/ (ids come from the server).
func draftElem(taskID string) ([]string, error) {
	if taskID == "" || strings.ContainsAny(taskID, `/\`) || strings.Contains(taskID, "..") {
		return nil, fmt.Errorf("invalid task id %q", taskID)
	}
	return []string{"drafts", taskID + ".json"}, nil
}

func (h Home) SaveDraft(d Draft) error {
	e, err := draftElem(d.TaskID)
	if err != nil {
		return err
	}
	return h.writeJSON(d, e...)
}

// LoadDraft returns an error satisfying errors.Is(err, os.ErrNotExist) when absent.
func (h Home) LoadDraft(taskID string) (Draft, error) {
	e, err := draftElem(taskID)
	if err != nil {
		return Draft{}, err
	}
	var d Draft
	if err := h.readJSON(&d, e...); err != nil {
		return Draft{}, err
	}
	return d, nil
}

// DeleteDraft is idempotent.
func (h Home) DeleteDraft(taskID string) error {
	e, err := draftElem(taskID)
	if err != nil {
		return err
	}
	if err := os.Remove(h.path(e...)); err != nil && !isNotExist(err) {
		return err
	}
	return nil
}

// ListDrafts returns all drafts, oldest first.
func (h Home) ListDrafts() ([]Draft, error) {
	ents, err := os.ReadDir(h.path("drafts"))
	if isNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Draft
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue // skips *.tmp* leftovers
		}
		d, err := h.LoadDraft(strings.TrimSuffix(name, ".json"))
		if err != nil {
			if isNotExist(err) {
				continue
			}
			return nil, err
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
