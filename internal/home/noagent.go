package home

import "os"

// NoAgent marks (noagent/<taskID>.json, 0600) a task accepted without the
// local agent (accept --no-run, asterism_accept): the person or the calling
// agent answers it, so nothing may run the local agent on it by itself, even
// when it comes back from input-required. An explicit `asterism run` still can.
// A leftover mark on a finished task is harmless.
type noAgentMark struct {
	TaskID string `json:"taskId"`
}

func noAgentElem(taskID string) ([]string, error) {
	e, err := draftElem(taskID)
	if err != nil {
		return nil, err
	}
	return []string{"noagent", e[1]}, nil
}

// MarkNoAgent records the mark.
func (h Home) MarkNoAgent(taskID string) error {
	e, err := noAgentElem(taskID)
	if err != nil {
		return err
	}
	return h.writeJSON(noAgentMark{TaskID: taskID}, e...)
}

// NoAgent says whether the task is marked.
func (h Home) NoAgent(taskID string) bool {
	e, err := noAgentElem(taskID)
	if err != nil {
		return false
	}
	_, err = os.Stat(h.path(e...))
	return err == nil
}

// ClearNoAgent is idempotent.
func (h Home) ClearNoAgent(taskID string) error {
	e, err := noAgentElem(taskID)
	if err != nil {
		return err
	}
	if err := os.Remove(h.path(e...)); err != nil && !isNotExist(err) {
		return err
	}
	return nil
}
