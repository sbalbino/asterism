// Package client talks to the asterism server over HTTPS with a pinned
// certificate fingerprint.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"asterism/internal/domain"
)

const (
	timeout   = 20 * time.Second
	maxAnswer = 64 << 20 // a thread answer carries every message, up to 1 MiB each

	// ClientVersionHeader carries Client.Version; the server answers with
	// LatestVersionHeader, the highest client version it has seen.
	ClientVersionHeader = "X-Asterism-Client-Version"
	LatestVersionHeader = "X-Asterism-Latest-Client-Version"
)

// Client is an API client bound to one server, fingerprint and token.
type Client struct {
	base  string
	token string
	http  *http.Client
	limit int64 // largest answer accepted; 0 means maxAnswer

	// Version is this client's version, sent with every request when set.
	Version string
	latest  atomic.Pointer[string] // the last valid LatestVersionHeader seen
}

// observe keeps the version the server announced in resp, reduced to its
// "X.Y.Z" (an old or tampered server may send free text after it). A server
// without the header (an older one) or with a value that is not a version
// leaves things as they are.
func (c *Client) observe(resp *http.Response) {
	if v, ok := domain.CanonicalVersion(resp.Header.Get(LatestVersionHeader)); ok {
		c.latest.Store(&v)
	}
}

// NewerVersion returns the latest client version ("X.Y.Z") the server announced when it
// is higher than Version (X.Y.Z only), and "" otherwise: no header seen yet, an
// equal or lower one, or a Version that is not a release ("dev").
func (c *Client) NewerVersion() string {
	if p := c.latest.Load(); p != nil && domain.NewerVersion(*p, c.Version) {
		return *p
	}
	return ""
}

func fingerprint(cs tls.ConnectionState) (string, error) {
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("server sent no certificate")
	}
	sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

func httpClient(verify func(tls.ConnectionState) error) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // chain validation replaced by the pin in VerifyConnection
				MinVersion:         tls.VersionTLS13,
				VerifyConnection:   verify,
			},
		},
		// Never follow redirects: the pin and the token belong to one server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// New returns a client for addr ("IP:port") that only talks to a server whose
// certificate has the given SHA-256 fingerprint (lowercase hex).
func New(addr, fp, token string) *Client {
	pinned := strings.ToLower(fp)
	return &Client{
		base:  "https://" + addr,
		token: token,
		http: httpClient(func(cs tls.ConnectionState) error {
			got, err := fingerprint(cs)
			if err != nil {
				return err
			}
			if got != pinned {
				return ErrFingerprintChanged
			}
			return nil
		}),
	}
}

// Probe connects without a pin, reads /v1/info and returns the fingerprint it
// observed. It fails when the server's own claim differs from the observed one.
func Probe(ctx context.Context, addr string) (string, Info, error) {
	var observed string
	c := &Client{base: "https://" + addr, http: httpClient(func(cs tls.ConnectionState) error {
		fp, err := fingerprint(cs)
		observed = fp
		return err
	})}
	info, err := c.Info(ctx)
	if err != nil {
		return "", Info{}, err
	}
	if info.TLSFingerprint != observed {
		return "", Info{}, fmt.Errorf("server reports fingerprint %q but presented %q", info.TLSFingerprint, observed)
	}
	return observed, info, nil
}

// do sends a request and decodes the JSON answer into out (when not nil).
func (c *Client) do(ctx context.Context, method, path string, q url.Values, hdr map[string]string, in, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.Version != "" {
		req.Header.Set(ClientVersionHeader, c.Version)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.observe(resp)
	limit := c.limit
	if limit <= 0 {
		limit = maxAnswer
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("server answer larger than %d MiB", limit>>20)
	}
	if resp.StatusCode >= 400 {
		return apiError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("invalid answer from server: %w", err)
	}
	return nil
}

func apiError(status int, data []byte) error {
	var eb struct {
		Error *struct{ Code, Message string } `json:"error"`
	}
	if json.Unmarshal(data, &eb) == nil && eb.Error != nil {
		return &APIError{Status: status, Code: eb.Error.Code, Message: eb.Error.Message}
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &APIError{Status: status, Message: msg}
}

func limitQuery(q url.Values, limit int) {
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
}

// Info reads GET /v1/info.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	err := c.do(ctx, "GET", "/v1/info", nil, nil, nil, &out)
	return out, err
}

// Register creates the agent; the token is returned once.
func (c *Client) Register(ctx context.Context, r RegisterIn) (Agent, string, error) {
	if r.Tags == nil {
		r.Tags = []string{}
	}
	in := struct {
		Name       string   `json:"name"`
		PersonName string   `json:"personName"`
		AgentName  string   `json:"agentName,omitempty"`
		Role       string   `json:"role"`
		Tags       []string `json:"tags"`
		PublicKey  string   `json:"publicKey"`
	}{r.Name, r.PersonName, r.AgentName, r.Role, r.Tags, r.PublicKey}
	var hdr map[string]string
	if r.AuthKey != "" {
		hdr = map[string]string{"X-Asterism-Auth-Key": r.AuthKey}
	}
	var out struct {
		Agent Agent  `json:"agent"`
		Token string `json:"token"`
	}
	if err := c.do(ctx, "POST", "/v1/agents", nil, hdr, in, &out); err != nil {
		return Agent{}, "", err
	}
	return out.Agent, out.Token, nil
}

// Me reads GET /v1/agents/me.
func (c *Client) Me(ctx context.Context) (Agent, error) {
	var out Agent
	err := c.do(ctx, "GET", "/v1/agents/me", nil, nil, nil, &out)
	return out, err
}

// UpdateMe patches the caller's agent (nil fields stay unchanged).
func (c *Client) UpdateMe(ctx context.Context, p AgentPatch) (Agent, error) {
	var out Agent
	err := c.do(ctx, "PATCH", "/v1/agents/me", nil, nil, p, &out)
	return out, err
}

// Agents lists agents, optionally filtered by tag and online status.
func (c *Client) Agents(ctx context.Context, tag string, online *bool) ([]Agent, error) {
	q := url.Values{}
	if tag != "" {
		q.Set("tag", tag)
	}
	if online != nil {
		q.Set("online", strconv.FormatBool(*online))
	}
	var out struct {
		Agents []Agent `json:"agents"`
	}
	err := c.do(ctx, "GET", "/v1/agents", q, nil, nil, &out)
	return out.Agents, err
}

// Agent reads one agent by name.
func (c *Client) Agent(ctx context.Context, name string) (Agent, error) {
	var out Agent
	err := c.do(ctx, "GET", "/v1/agents/"+url.PathEscape(name), nil, nil, nil, &out)
	return out, err
}

// CreateThread opens a thread, optionally with its first message.
func (c *Client) CreateThread(ctx context.Context, in NewThreadIn) (Thread, *Message, *Task, error) {
	var out struct {
		Thread  Thread   `json:"thread"`
		Message *Message `json:"message"`
		Task    *Task    `json:"task"`
	}
	if err := c.do(ctx, "POST", "/v1/threads", nil, nil, in, &out); err != nil {
		return Thread{}, nil, nil, err
	}
	return out.Thread, out.Message, out.Task, nil
}

// Threads lists the threads visible to the caller (limit <= 0: server default).
func (c *Client) Threads(ctx context.Context, limit int) ([]Thread, error) {
	q := url.Values{}
	limitQuery(q, limit)
	var out struct {
		Threads []Thread `json:"threads"`
	}
	err := c.do(ctx, "GET", "/v1/threads", q, nil, nil, &out)
	return out.Threads, err
}

// Thread reads a thread with its messages and tasks, oldest first.
func (c *Client) Thread(ctx context.Context, id string) (Thread, []Message, []Task, error) {
	var out struct {
		Thread   Thread    `json:"thread"`
		Messages []Message `json:"messages"`
		Tasks    []Task    `json:"tasks"`
	}
	if err := c.do(ctx, "GET", "/v1/threads/"+url.PathEscape(id), nil, nil, nil, &out); err != nil {
		return Thread{}, nil, nil, err
	}
	return out.Thread, out.Messages, out.Tasks, nil
}

// PostMessage adds a message to a thread; a request also creates a task.
func (c *Client) PostMessage(ctx context.Context, threadID string, in MessageIn) (Message, *Task, error) {
	var out struct {
		Message Message `json:"message"`
		Task    *Task   `json:"task"`
	}
	if err := c.do(ctx, "POST", "/v1/threads/"+url.PathEscape(threadID)+"/messages", nil, nil, in, &out); err != nil {
		return Message{}, nil, err
	}
	return out.Message, out.Task, nil
}

// Release clears the responsible agent of a group thread.
func (c *Client) Release(ctx context.Context, threadID string) (Thread, error) {
	var out struct {
		Thread Thread `json:"thread"`
	}
	err := c.do(ctx, "POST", "/v1/threads/"+url.PathEscape(threadID)+"/release", nil, nil, nil, &out)
	return out.Thread, err
}

// Archive archives a thread for me only (the server refuses one with open tasks).
func (c *Client) Archive(ctx context.Context, threadID string) (Thread, error) {
	var out struct {
		Thread Thread `json:"thread"`
	}
	err := c.do(ctx, "POST", "/v1/threads/"+url.PathEscape(threadID)+"/archive", nil, nil, nil, &out)
	return out.Thread, err
}

// Unarchive brings a thread back to my list.
func (c *Client) Unarchive(ctx context.Context, threadID string) (Thread, error) {
	var out struct {
		Thread Thread `json:"thread"`
	}
	err := c.do(ctx, "POST", "/v1/threads/"+url.PathEscape(threadID)+"/unarchive", nil, nil, nil, &out)
	return out.Thread, err
}

// Tasks lists tasks (state "" = any; limit <= 0: server default).
func (c *Client) Tasks(ctx context.Context, state domain.State, actionable bool, limit int) ([]Task, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", string(state))
	}
	if actionable {
		q.Set("actionable", "true")
	}
	limitQuery(q, limit)
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	err := c.do(ctx, "GET", "/v1/tasks", q, nil, nil, &out)
	return out.Tasks, err
}

// Task reads one task.
func (c *Client) Task(ctx context.Context, id string) (Task, error) {
	var out Task
	err := c.do(ctx, "GET", "/v1/tasks/"+url.PathEscape(id), nil, nil, nil, &out)
	return out, err
}

// Accept moves a task to working (and claims an unclaimed group thread).
func (c *Client) Accept(ctx context.Context, id string, in AcceptIn) (Task, Thread, error) {
	var out struct {
		Task   Task   `json:"task"`
		Thread Thread `json:"thread"`
	}
	err := c.do(ctx, "POST", "/v1/tasks/"+url.PathEscape(id)+"/accept", nil, nil, in, &out)
	return out.Task, out.Thread, err
}

// Act runs reject, fail, cancel, complete, request-input or provide-input;
// the body becomes a message of the thread.
func (c *Client) Act(ctx context.Context, id string, a domain.Action, in ActIn) (Task, *Message, error) {
	switch a {
	case domain.Reject, domain.Fail, domain.Cancel, domain.Complete, domain.RequestInput, domain.ProvideInput:
	default:
		return Task{}, nil, fmt.Errorf("unsupported action %q", a)
	}
	var out struct {
		Task    Task     `json:"task"`
		Message *Message `json:"message"`
	}
	if err := c.do(ctx, "POST", "/v1/tasks/"+url.PathEscape(id)+"/"+string(a), nil, nil, in, &out); err != nil {
		return Task{}, nil, err
	}
	return out.Task, out.Message, nil
}

// SetMode changes the caller's mode on a task.
func (c *Client) SetMode(ctx context.Context, id string, m domain.Mode) (Task, error) {
	var out struct {
		Task Task `json:"task"`
	}
	in := struct {
		Mode domain.Mode `json:"mode"`
	}{m}
	err := c.do(ctx, "POST", "/v1/tasks/"+url.PathEscape(id)+"/mode", nil, nil, in, &out)
	return out.Task, err
}

// SetVerdict records the pre-evaluation verdict (assignee only).
func (c *Client) SetVerdict(ctx context.Context, id string, v domain.Verdict) (Task, error) {
	var out struct {
		Task Task `json:"task"`
	}
	in := struct {
		Verdict domain.Verdict `json:"verdict"`
	}{v}
	err := c.do(ctx, "POST", "/v1/tasks/"+url.PathEscape(id)+"/verdict", nil, nil, in, &out)
	return out.Task, err
}

// Events reads the feed after since; it returns the new cursor and whether more
// events are waiting.
func (c *Client) Events(ctx context.Context, since int64, limit int) ([]Event, int64, bool, error) {
	q := url.Values{"since": {strconv.FormatInt(since, 10)}}
	limitQuery(q, limit)
	var out struct {
		Events []Event `json:"events"`
		Cursor int64   `json:"cursor"`
		More   bool    `json:"more"`
	}
	if err := c.do(ctx, "GET", "/v1/events", q, nil, nil, &out); err != nil {
		return nil, 0, false, err
	}
	return out.Events, out.Cursor, out.More, nil
}

// CreateNote publishes a memory note.
func (c *Client) CreateNote(ctx context.Context, in NoteIn) (Note, error) {
	var out struct {
		Note Note `json:"note"`
	}
	err := c.do(ctx, "POST", "/v1/notes", nil, nil, in, &out)
	return out.Note, err
}

// Notes lists active notes without body, newest first, optionally by author
// and tag (limit <= 0: server default).
func (c *Client) Notes(ctx context.Context, author, tag string, limit int) ([]Note, error) {
	q := url.Values{}
	if author != "" {
		q.Set("author", author)
	}
	if tag != "" {
		q.Set("tag", tag)
	}
	limitQuery(q, limit)
	var out struct {
		Notes []Note `json:"notes"`
	}
	err := c.do(ctx, "GET", "/v1/notes", q, nil, nil, &out)
	return out.Notes, err
}

// Note reads one active note with its body.
func (c *Client) Note(ctx context.Context, id string) (Note, error) {
	var out Note
	err := c.do(ctx, "GET", "/v1/notes/"+url.PathEscape(id), nil, nil, nil, &out)
	return out, err
}

// UpdateNote edits a note of the caller.
func (c *Client) UpdateNote(ctx context.Context, id string, p NotePatch) (Note, error) {
	var out struct {
		Note Note `json:"note"`
	}
	err := c.do(ctx, "PATCH", "/v1/notes/"+url.PathEscape(id), nil, nil, p, &out)
	return out.Note, err
}

// RetireNote retires a note of the caller; the server erases title and body.
func (c *Client) RetireNote(ctx context.Context, id string) (Note, error) {
	var out struct {
		Note Note `json:"note"`
	}
	err := c.do(ctx, "POST", "/v1/notes/"+url.PathEscape(id)+"/retire", nil, nil, nil, &out)
	return out.Note, err
}

// SearchNotes searches the active notes (limit <= 0: server default). lexOnly
// asks for keyword matching only.
func (c *Client) SearchNotes(ctx context.Context, q string, limit int, lexOnly bool) (NoteSearch, error) {
	v := url.Values{"q": {q}}
	limitQuery(v, limit)
	if lexOnly {
		v.Set("lex", "true")
	}
	var out NoteSearch
	err := c.do(ctx, "GET", "/v1/notes/search", v, nil, nil, &out)
	return out, err
}
