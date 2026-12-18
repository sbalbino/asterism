// Package domain holds the asterism types, validation and the pure rules
// for visibility and task transitions.
package domain

import "time"

type ThreadKind string

const (
	Direct ThreadKind = "direct"
	Group  ThreadKind = "group"
)

type MessageKind string

const (
	// Info is kept only to read old threads; new messages cannot use it.
	Info           MessageKind = "info"
	Request        MessageKind = "request"
	Response       MessageKind = "response"
	ContextRequest MessageKind = "context-request"
	Context        MessageKind = "context"
)

type State string

const (
	Submitted State = "submitted"
	Working   State = "working"
	// InputRequired: the assignee asked the requester for more context.
	InputRequired State = "input-required"
	Completed     State = "completed"
	Rejected      State = "rejected"
	Canceled      State = "canceled"
	Failed        State = "failed"
	Expired       State = "expired"
)

// States lists every task state.
var States = []State{Submitted, Working, InputRequired, Completed, Rejected, Canceled, Failed, Expired}

// Terminal reports whether no further transition is possible.
func (s State) Terminal() bool {
	switch s {
	case Completed, Rejected, Canceled, Failed, Expired:
		return true
	}
	return false
}

// Valid reports whether s is a known state.
func (s State) Valid() bool {
	for _, v := range States {
		if v == s {
			return true
		}
	}
	return false
}

type Action string

const (
	Accept   Action = "accept"
	Reject   Action = "reject"
	Complete Action = "complete"
	Fail     Action = "fail"
	Cancel   Action = "cancel"

	RequestInput Action = "request-input"
	ProvideInput Action = "provide-input"
)

// Mode says whether an agent's messages need human review (Manual) or go out
// by themselves (Auto).
type Mode string

const (
	Manual Mode = "manual"
	Auto   Mode = "auto"
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == Manual || m == Auto }

// Via records how a message left the client.
type Via string

const (
	Reviewed Via = "reviewed"
	AutoSent Via = "auto"
	// Person: the person wrote the message themselves, not their agent.
	Person Via = "person"
)

// Valid reports whether v is a known via.
func (v Via) Valid() bool { return v == Reviewed || v == AutoSent || v == Person }

// Verdict is the result of the pre-evaluation of a request.
type Verdict string

const (
	Safe       Verdict = "seguro"
	Suspicious Verdict = "suspeito"
	OutOfScope Verdict = "fora_da_atuacao"
)

// Valid reports whether v is a known verdict.
func (v Verdict) Valid() bool { return v == Safe || v == Suspicious || v == OutOfScope }

// Alerts counts the pre-check alerts the assignee saw when accepting.
type Alerts struct{ High, Medium int64 }

type Agent struct {
	Name, Role, PublicKey string
	PersonName, AgentName string // AgentName may be empty
	Tags                  []string
	CreatedAt, UpdatedAt  time.Time
	LastSeenAt            *time.Time
}

// Thread uses "" for NULL columns.
type Thread struct {
	ID                                          string
	Kind                                        ThreadKind
	Title, Creator, Recipient, Tag, Responsible string
	CreatedAt, UpdatedAt                        time.Time
	// ArchivedAt is when the thread was archived for the caller: by hand, or
	// automatically (ArchivedAuto) after it stayed still. nil when it is not
	// archived for the caller, or when activity came after the archiving.
	ArchivedAt   *time.Time
	ArchivedAuto bool
}

type Message struct {
	ID, ThreadID, Sender string
	Kind                 MessageKind
	TaskID, Body         string
	Via                  Via // "" when unknown (old messages)
	CreatedAt            time.Time
}

type Task struct {
	ID, ThreadID, MessageID, Requester, Assignee string
	State                                        State
	TTLSeconds                                   int64
	ExpiresAt, CreatedAt, UpdatedAt              time.Time
	AcceptedAt, FinishedAt                       *time.Time
	Actions                                      []Action

	RequesterMode, AssigneeMode Mode // AssigneeMode is "" before the accept
	// Verdict and AcceptAlerts are only shown to the assignee (see docs/api.md).
	Verdict      Verdict
	AcceptAlerts *Alerts
}

// Event carries metadata only, never titles or bodies.
type Event struct {
	ID                                       int64
	Type, Actor, ThreadID, TaskID, MessageID string
	NoteID                                   string
	FromState, ToState                       State
	CreatedAt                                time.Time
}

// Note is a shared memory note. A retired note keeps its id, author, tags and
// dates, but Title and Body are empty.
type Note struct {
	ID, Author, Title, Body string
	Tags                    []string
	CreatedAt, UpdatedAt    time.Time
	RetiredAt               *time.Time
}

type Metrics struct {
	Since              *time.Time
	Tasks              map[State]int64
	Accepted           int64
	AvgSecondsToAccept *float64
}
