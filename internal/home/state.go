package home

import "sort"

// State is state.json; only the app writes it.
type State struct {
	Cursor int64 `json:"cursor"`
}

// LoadState returns the state and whether the file existed.
func (h Home) LoadState() (State, bool, error) {
	var s State
	if err := h.readJSON(&s, "state.json"); err != nil {
		if isNotExist(err) {
			return State{}, false, nil
		}
		return State{}, false, err
	}
	return s, true, nil
}

func (h Home) SaveState(s State) error { return h.writeJSON(s, "state.json") }

// Dismissed returns the task ids refused locally (dismissed.json).
func (h Home) Dismissed() (map[string]bool, error) {
	var ids []string
	if err := h.readJSON(&ids, "dismissed.json"); err != nil && !isNotExist(err) {
		return nil, err
	}
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m, nil
}

// Dismiss records a task as refused locally.
func (h Home) Dismiss(taskID string) error {
	m, err := h.Dismissed()
	if err != nil {
		return err
	}
	m[taskID] = true
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return h.writeJSON(ids, "dismissed.json")
}
