package client

import (
	"time"

	"asterism/internal/domain"
)

// Agent is an agent as the server shows it.
type Agent struct {
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	Tags       []string   `json:"tags"`
	PublicKey  string     `json:"publicKey"`
	PersonName string     `json:"personName"`
	AgentName  string     `json:"agentName,omitempty"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// Thread is a conversation. Encrypted is filled by the core, never by the server.
type Thread struct {
	ID           string            `json:"id"`
	Kind         domain.ThreadKind `json:"kind"`
	Title        string            `json:"title"`
	Creator      string            `json:"creator"`
	Recipient    string            `json:"recipient,omitempty"`
	Tag          string            `json:"tag,omitempty"`
	Responsible  string            `json:"responsible,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
	ArchivedAt   *time.Time        `json:"archivedAt,omitempty"`   // archived for me; nil once something new happens
	ArchivedAuto bool              `json:"archivedAuto,omitempty"` // archived by the server because it stayed still
	Encrypted    bool              `json:"encrypted,omitempty"`
}

// Message is one message of a thread. Encrypted is filled by the core.
type Message struct {
	ID        string             `json:"id"`
	ContextID string             `json:"contextId"`
	Sender    string             `json:"sender"`
	Kind      domain.MessageKind `json:"kind"`
	TaskID    string             `json:"taskId,omitempty"`
	Body      string             `json:"body"`
	Via       domain.Via         `json:"via,omitempty"`
	CreatedAt time.Time          `json:"createdAt"`
	Encrypted bool               `json:"encrypted,omitempty"`
}

// Task is a request and its state; Actions are what the caller may do now.
type Task struct {
	ID         string          `json:"id"`
	ContextID  string          `json:"contextId"`
	MessageID  string          `json:"messageId"`
	Requester  string          `json:"requester"`
	Assignee   string          `json:"assignee,omitempty"`
	State      domain.State    `json:"state"`
	TTLSeconds int64           `json:"ttlSeconds"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	AcceptedAt *time.Time      `json:"acceptedAt,omitempty"`
	FinishedAt *time.Time      `json:"finishedAt,omitempty"`
	Actions    []domain.Action `json:"actions"`

	RequesterMode domain.Mode    `json:"requesterMode,omitempty"`
	AssigneeMode  domain.Mode    `json:"assigneeMode,omitempty"`
	Verdict       domain.Verdict `json:"verdict,omitempty"`
	AcceptAlerts  *Alerts        `json:"acceptAlerts,omitempty"`
}

// Alerts counts the pre-check alerts the assignee saw when accepting.
type Alerts struct {
	High   int `json:"high"`
	Medium int `json:"medium"`
}

// Event is a metadata-only entry of the event feed.
type Event struct {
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

// MessageIn is the body of a message to send.
type MessageIn struct {
	Kind       domain.MessageKind `json:"kind"`
	Body       string             `json:"body"`
	TTLSeconds int64              `json:"ttlSeconds,omitempty"`
	Mode       domain.Mode        `json:"mode,omitempty"`
	Via        domain.Via         `json:"via,omitempty"`
}

// NewThreadIn is the body of POST /v1/threads.
type NewThreadIn struct {
	Kind      domain.ThreadKind `json:"kind"`
	Recipient string            `json:"recipient,omitempty"`
	Tag       string            `json:"tag,omitempty"`
	Title     string            `json:"title"`
	Message   *MessageIn        `json:"message,omitempty"`
}

// Info is the answer of GET /v1/info.
type Info struct {
	Version        string `json:"version"`
	TLSFingerprint string `json:"tlsFingerprint"`
	Auth           string `json:"auth"`
	StreamPort     int    `json:"streamPort,omitempty"`
	// LatestClientVersion is the highest client version the server has seen;
	// empty on a server that does not track it.
	LatestClientVersion string `json:"latestClientVersion,omitempty"`
}

// RegisterIn is what Register sends. AuthKey goes in a header, not the body.
type RegisterIn struct {
	Name, PersonName, AgentName, Role string
	Tags                              []string
	PublicKey, AuthKey                string
}

// AgentPatch is the body of PATCH /v1/agents/me (nil leaves a field as is).
type AgentPatch struct {
	Role       *string   `json:"role,omitempty"`
	Tags       *[]string `json:"tags,omitempty"`
	PersonName *string   `json:"personName,omitempty"`
	AgentName  *string   `json:"agentName,omitempty"`
}

// AcceptIn is the body of POST /v1/tasks/{id}/accept.
type AcceptIn struct {
	Mode   domain.Mode `json:"mode,omitempty"`
	Alerts Alerts      `json:"alerts"`
}

// ActIn is the body of the task actions.
type ActIn struct {
	Body string     `json:"body,omitempty"`
	Via  domain.Via `json:"via,omitempty"`
}

// Note is a memory note. Body is empty in lists and after a retirement; a
// retired note has no title either.
type Note struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Author    string     `json:"author"`
	Tags      []string   `json:"tags"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	RetiredAt *time.Time `json:"retiredAt,omitempty"`
	Body      string     `json:"body,omitempty"`
}

// NoteIn is the body of POST /v1/notes.
type NoteIn struct {
	Title string   `json:"title"`
	Body  string   `json:"body"`
	Tags  []string `json:"tags,omitempty"`
}

// NotePatch is the body of PATCH /v1/notes/{id} (nil leaves a field as is).
type NotePatch struct {
	Title *string   `json:"title,omitempty"`
	Body  *string   `json:"body,omitempty"`
	Tags  *[]string `json:"tags,omitempty"`
}

// NoteHit is one search result; Score only compares within one answer.
type NoteHit struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Tags      []string  `json:"tags"`
	UpdatedAt time.Time `json:"updatedAt"`
	Score     float64   `json:"score"`
	Snippet   string    `json:"snippet"`
}

// NoteSearch is the answer of GET /v1/notes/search. Engine is "meilisearch"
// or "basic" (a plain keyword scan done by the server).
type NoteSearch struct {
	Engine  string    `json:"engine"`
	Results []NoteHit `json:"results"`
}
