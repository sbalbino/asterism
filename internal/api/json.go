package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"asterism/internal/domain"
)

const maxBodyBytes = 2 << 20

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// decode reads a JSON body limited to 2 MiB. Unknown fields are accepted and
// an empty body leaves v untouched.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	err := json.NewDecoder(r.Body).Decode(v)
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return domain.E(domain.CodeTooLarge, "request body larger than %d bytes", maxBodyBytes)
	}
	return domain.E(domain.CodeInvalidRequest, "invalid JSON body")
}

// ---- views ----

type agentView struct {
	Name       string     `json:"name"`
	PersonName string     `json:"personName"`
	AgentName  string     `json:"agentName,omitempty"`
	Role       string     `json:"role"`
	Tags       []string   `json:"tags"`
	PublicKey  string     `json:"publicKey"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

func (s *Server) agentView(a domain.Agent) agentView {
	tags := a.Tags
	if tags == nil {
		tags = []string{}
	}
	var online bool
	if s.Hub != nil {
		online = s.Hub.Online(a.Name)
	} else {
		online = a.LastSeenAt != nil && s.now().Sub(*a.LastSeenAt) <= s.OnlineWindow
	}
	return agentView{a.Name, a.PersonName, a.AgentName, a.Role, tags, a.PublicKey, online, a.LastSeenAt, a.CreatedAt}
}

type threadView struct {
	ID           string            `json:"id"`
	Kind         domain.ThreadKind `json:"kind"`
	Title        string            `json:"title"`
	Creator      string            `json:"creator"`
	Recipient    string            `json:"recipient,omitempty"`
	Tag          string            `json:"tag,omitempty"`
	Responsible  string            `json:"responsible,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
	ArchivedAt   *time.Time        `json:"archivedAt,omitempty"`
	ArchivedAuto bool              `json:"archivedAuto,omitempty"`
}

func threadViewOf(t domain.Thread) threadView {
	return threadView{t.ID, t.Kind, t.Title, t.Creator, t.Recipient, t.Tag, t.Responsible, t.CreatedAt, t.UpdatedAt, t.ArchivedAt, t.ArchivedAuto}
}

type messageView struct {
	ID        string             `json:"id"`
	ContextID string             `json:"contextId"`
	Sender    string             `json:"sender"`
	Kind      domain.MessageKind `json:"kind"`
	TaskID    string             `json:"taskId,omitempty"`
	Via       domain.Via         `json:"via,omitempty"`
	Body      string             `json:"body"`
	CreatedAt time.Time          `json:"createdAt"`
}

func messageViewOf(m domain.Message) messageView {
	return messageView{m.ID, m.ThreadID, m.Sender, m.Kind, m.TaskID, m.Via, m.Body, m.CreatedAt}
}

type taskView struct {
	ID         string       `json:"id"`
	ContextID  string       `json:"contextId"`
	MessageID  string       `json:"messageId"`
	Requester  string       `json:"requester"`
	Assignee   string       `json:"assignee,omitempty"`
	State      domain.State `json:"state"`
	TTLSeconds int64        `json:"ttlSeconds"`
	ExpiresAt  time.Time    `json:"expiresAt"`
	CreatedAt  time.Time    `json:"createdAt"`
	UpdatedAt  time.Time    `json:"updatedAt"`
	AcceptedAt *time.Time   `json:"acceptedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`

	RequesterMode domain.Mode `json:"requesterMode"`
	AssigneeMode  domain.Mode `json:"assigneeMode,omitempty"`
	// Verdict and AcceptAlerts are only set for the assignee: the store clears
	// them for anyone else, and omitempty keeps them out of the JSON.
	Verdict      domain.Verdict `json:"verdict,omitempty"`
	AcceptAlerts *alertsView    `json:"acceptAlerts,omitempty"`

	Actions []domain.Action `json:"actions"`
}

type alertsView struct {
	High   int64 `json:"high"`
	Medium int64 `json:"medium"`
}

func taskViewOf(t domain.Task) taskView {
	actions := t.Actions
	if actions == nil {
		actions = []domain.Action{}
	}
	v := taskView{
		ID: t.ID, ContextID: t.ThreadID, MessageID: t.MessageID, Requester: t.Requester, Assignee: t.Assignee,
		State: t.State, TTLSeconds: t.TTLSeconds, ExpiresAt: t.ExpiresAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		AcceptedAt: t.AcceptedAt, FinishedAt: t.FinishedAt,
		RequesterMode: t.RequesterMode, AssigneeMode: t.AssigneeMode, Verdict: t.Verdict, Actions: actions,
	}
	if t.AcceptAlerts != nil {
		v.AcceptAlerts = &alertsView{t.AcceptAlerts.High, t.AcceptAlerts.Medium}
	}
	return v
}

func taskViewPtr(t *domain.Task) *taskView {
	if t == nil {
		return nil
	}
	v := taskViewOf(*t)
	return &v
}

func messageViewPtr(m *domain.Message) *messageView {
	if m == nil {
		return nil
	}
	v := messageViewOf(*m)
	return &v
}

type eventView struct {
	ID        int64        `json:"id"`
	Type      string       `json:"type"`
	Actor     string       `json:"actor,omitempty"`
	ContextID string       `json:"contextId,omitempty"`
	TaskID    string       `json:"taskId,omitempty"`
	MessageID string       `json:"messageId,omitempty"`
	NoteID    string       `json:"noteId,omitempty"`
	FromState domain.State `json:"fromState,omitempty"`
	ToState   domain.State `json:"toState,omitempty"`
	CreatedAt time.Time    `json:"createdAt"`
}

func eventViewOf(e domain.Event) eventView {
	return eventView{e.ID, e.Type, e.Actor, e.ThreadID, e.TaskID, e.MessageID, e.NoteID, e.FromState, e.ToState, e.CreatedAt}
}

// ---- query parameters ----

func badParam(name string) error {
	return domain.E(domain.CodeInvalidRequest, "invalid %s parameter", name)
}

// limitParam: absent = 100, above 500 is capped, anything else invalid is a 400.
func limitParam(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 100, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, badParam("limit")
	}
	return min(n, 500), nil
}

func boolParam(r *http.Request, name string) (*bool, error) {
	v := r.URL.Query().Get(name)
	switch v {
	case "":
		return nil, nil
	case "true", "false":
		b := v == "true"
		return &b, nil
	}
	return nil, badParam(name)
}
