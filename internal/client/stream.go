package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// idleTimeout is how long Stream waits for a frame before it gives up. The
// server pings every 25 s. It is a variable so tests can shorten it.
var idleTimeout = 75 * time.Second

// ErrStreamIdle is returned by Stream when no frame arrived within idleTimeout.
var ErrStreamIdle = errors.New("stream idle")

// StreamEvent is one frame of the real-time channel.
type StreamEvent struct {
	Kind   string // "event", "ready" or "ping"
	Event  Event  // filled when Kind is "event"
	Cursor int64  // the event id ("event") or the server cursor ("ready", "ping")
}

// Stream reads GET /v1/stream on the given port of the server host, with the
// same pinned certificate and the token in the header. since < 0 starts at the
// present; otherwise the events after since are resent first. It calls fn for
// every frame and returns when the context ends (ctx.Err()), fn fails (its
// error), the read fails, or no frame arrives for idleTimeout (ErrStreamIdle).
func (c *Client) Stream(ctx context.Context, port int, since int64, fn func(StreamEvent) error) error {
	bu, err := url.Parse(c.base)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: bu.Scheme, Host: net.JoinHostPort(bu.Hostname(), strconv.Itoa(port)), Path: "/v1/stream"}
	if since >= 0 {
		u.RawQuery = url.Values{"since": {strconv.FormatInt(since, 10)}}.Encode()
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, "GET", u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.Version != "" {
		req.Header.Set(ClientVersionHeader, c.Version)
	}
	hc := *c.http // same transport and pin; no overall timeout for a long-lived body
	hc.Timeout = 0
	var idle atomic.Bool
	watchdog := time.AfterFunc(idleTimeout, func() { idle.Store(true); cancel() })
	defer watchdog.Stop()

	resp, err := hc.Do(req)
	if err != nil {
		return streamErr(ctx, &idle, err)
	}
	defer resp.Body.Close()
	c.observe(resp)
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return apiError(resp.StatusCode, data)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	var kind string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" { // end of frame (a comment-only frame also counts as life)
			watchdog.Reset(idleTimeout)
			if kind != "" || len(data) > 0 {
				ev, ok, err := parseFrame(kind, strings.Join(data, "\n"))
				if err != nil {
					return err
				}
				if ok {
					if err := fn(ev); err != nil {
						return err
					}
				}
			}
			kind, data = "", nil
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, val, _ := strings.Cut(line, ":")
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "event":
			kind = val
		case "data":
			data = append(data, val)
		} // "id" and unknown fields: the cursor travels in the payload
	}
	if err := sc.Err(); err != nil {
		return streamErr(ctx, &idle, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if idle.Load() {
		return ErrStreamIdle
	}
	return fmt.Errorf("stream closed by server: %w", io.EOF)
}

func streamErr(ctx context.Context, idle *atomic.Bool, err error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if idle.Load() {
		return ErrStreamIdle
	}
	return err
}

func parseFrame(kind, data string) (StreamEvent, bool, error) {
	switch kind {
	case "event":
		var ev Event
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return StreamEvent{}, false, fmt.Errorf("invalid stream event: %w", err)
		}
		return StreamEvent{Kind: kind, Event: ev, Cursor: ev.ID}, true, nil
	case "ready", "ping":
		var cur struct {
			Cursor int64 `json:"cursor"`
		}
		if err := json.Unmarshal([]byte(data), &cur); err != nil {
			return StreamEvent{}, false, fmt.Errorf("invalid stream %s: %w", kind, err)
		}
		return StreamEvent{Kind: kind, Cursor: cur.Cursor}, true, nil
	}
	return StreamEvent{}, false, nil // unknown kinds are skipped
}
