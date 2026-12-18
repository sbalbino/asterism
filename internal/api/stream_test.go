package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"asterism/internal/api"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

// frame is one SSE frame as read from the wire.
type frame struct {
	Event, ID, Data, Raw string
}

type sseConn struct {
	t      *testing.T
	resp   *http.Response
	frames chan frame
	cancel context.CancelFunc
}

// openStream opens GET /v1/stream and reads frames in the background.
func (e *env) openStream(token, query string) *sseConn {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", e.streamURL+"/v1/stream"+query, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		e.t.Fatalf("stream %s = %d %s", query, resp.StatusCode, body)
	}
	c := &sseConn{t: e.t, resp: resp, frames: make(chan frame, 256), cancel: cancel}
	go func() {
		defer close(c.frames)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var f frame
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				c.frames <- f
				f = frame{}
				continue
			}
			f.Raw += line + "\n"
			k, v, _ := strings.Cut(line, ": ")
			switch k {
			case "event":
				f.Event = v
			case "id":
				f.ID = v
			case "data":
				f.Data = v
			}
		}
	}()
	return c
}

// next waits for the next frame.
func (c *sseConn) next(within time.Duration) frame {
	c.t.Helper()
	select {
	case f, ok := <-c.frames:
		if !ok {
			c.t.Fatal("stream closed")
		}
		return f
	case <-time.After(within):
		c.t.Fatalf("no frame within %v", within)
	}
	return frame{}
}

// nextEvent skips nothing: it expects an "event" frame and decodes it.
func (c *sseConn) nextEvent(within time.Duration) obj {
	c.t.Helper()
	f := c.next(within)
	if f.Event != "event" {
		c.t.Fatalf("frame %q, want event: %+v", f.Event, f)
	}
	var ev obj
	if err := json.Unmarshal([]byte(f.Data), &ev); err != nil {
		c.t.Fatalf("event data %q: %v", f.Data, err)
	}
	if f.ID != itoa(ev["id"].(float64)) {
		c.t.Fatalf("frame id %q, event %v", f.ID, ev)
	}
	return ev
}

func (c *sseConn) ready(within time.Duration) float64 {
	c.t.Helper()
	f := c.next(within)
	var cur struct{ Cursor float64 }
	if f.Event != "ready" || json.Unmarshal([]byte(f.Data), &cur) != nil || f.Raw != "event: ready\ndata: "+f.Data+"\n" {
		c.t.Fatalf("want ready, got %+v", f)
	}
	return cur.Cursor
}

func (c *sseConn) expectEnd(within time.Duration) {
	c.t.Helper()
	deadline := time.After(within)
	for {
		select {
		case _, ok := <-c.frames:
			if !ok {
				return
			}
		case <-deadline:
			c.t.Fatal("stream still open")
		}
	}
}

func TestStreamCatchUpThenLive(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		e.register("bob", "review")
		groupTask(e, alice, "")

		c := e.openStream(alice, "?since=0")
		if ct := c.resp.Header.Get("Content-Type"); ct != "text/event-stream; charset=utf-8" ||
			c.resp.Header.Get("Cache-Control") != "no-store" || c.resp.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatalf("headers %v", c.resp.Header)
		}
		// the same events, in the same order, as /v1/events
		feed := list(e.ok(alice, "GET", "/v1/events?since=0", nil), "events")
		for i, want := range feed {
			got := c.nextEvent(time.Second)
			if got["id"] != want.(obj)["id"] || got["type"] != want.(obj)["type"] {
				t.Fatalf("event %d: %v, want %v", i, got, want)
			}
		}
		cursor := c.ready(time.Second)
		if cursor != feed[len(feed)-1].(obj)["id"] {
			t.Fatalf("ready cursor %v, feed %v", cursor, feed[len(feed)-1])
		}

		// then live, well under a second
		start := time.Now()
		e.register("carol")
		ev := c.nextEvent(time.Second)
		if str(ev, "type") != "agent.registered" || str(ev, "actor") != "carol" || ev["id"] != cursor+1 {
			t.Fatalf("live event %v", ev)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("took %v", d)
		}
	})
}

func TestStreamWithoutSinceHasNoHistory(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		e.register("bob")
		last := e.ok(alice, "GET", "/v1/events", nil)["cursor"].(float64)

		c := e.openStream(alice, "")
		if got := c.ready(time.Second); got != last {
			t.Fatalf("ready cursor %v, want %v", got, last)
		}
		e.register("carol")
		if ev := c.nextEvent(time.Second); ev["id"] != last+1 {
			t.Fatalf("first event %v", ev)
		}
		// resuming from a cursor resends only what comes after it
		d := e.openStream(alice, "?since="+itoa(last))
		if ev := d.nextEvent(time.Second); ev["id"] != last+1 {
			t.Fatalf("resumed event %v", ev)
		}
		d.ready(time.Second)
	})
}

func TestStreamVisibility(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		bob := e.register("bob")
		mallory := e.register("mallory")
		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "direct", "recipient": "bob", "title": armor,
			"message": obj{"kind": "request", "body": armor},
		})
		thread := str(created, "thread", "id")

		spy := e.openStream(mallory, "?since=0")
		peer := e.openStream(bob, "?since=0")
		var peerSaw bool
		for f := peer.next(time.Second); f.Event != "ready"; f = peer.next(time.Second) {
			peerSaw = peerSaw || strings.Contains(f.Data, thread)
		}
		if !peerSaw {
			t.Fatal("the recipient did not get the thread's events")
		}
		// live events of the direct thread, then a global one as a marker
		e.ok(bob, "POST", "/v1/tasks/"+str(created, "task", "id")+"/accept", nil)
		e.ok(alice, "POST", "/v1/threads/"+thread+"/messages", obj{"kind": "request", "body": armor})
		e.register("zed")
		for {
			f := spy.next(time.Second)
			if strings.Contains(f.Raw, thread) {
				t.Fatalf("mallory got an event of the direct thread: %+v", f)
			}
			if strings.Contains(f.Data, `"actor":"zed"`) {
				break
			}
		}
	})
}

func TestStreamHidesReviewData(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		_, task := groupTask(e, alice, "")
		c := e.openStream(alice, "")
		c.ready(time.Second)
		e.ok(bob, "POST", "/v1/tasks/"+task+"/accept", obj{"alerts": obj{"high": 5}})
		e.ok(bob, "POST", "/v1/tasks/"+task+"/verdict", obj{"verdict": "suspeito"})
		for {
			f := c.next(time.Second)
			if strings.Contains(f.Raw, "suspeito") || strings.Contains(f.Data, "verdict") || strings.Contains(f.Data, "acceptAlerts") {
				t.Fatalf("review data in %+v", f)
			}
			if strings.Contains(f.Data, `"task.evaluated"`) {
				if strings.Contains(f.Data, "State") {
					t.Fatalf("evaluated event with states: %s", f.Data)
				}
				return
			}
		}
	})
}

func TestStreamPing(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub, func(srv *api.Server) { srv.StreamPing = 50 * time.Millisecond })
		alice := e.register("alice")
		c := e.openStream(alice, "")
		cursor := c.ready(time.Second)
		for i := 0; i < 2; i++ {
			f := c.next(time.Second)
			if f.Event != "ping" || f.Data != `{"cursor":`+itoa(cursor)+`}` || f.ID != "" {
				t.Fatalf("ping %+v", f)
			}
		}
	})
}

func TestStreamErrors(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		get := func(token, query string) (int, string) {
			req, _ := http.NewRequest("GET", e.streamURL+"/v1/stream"+query, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			var out obj
			json.Unmarshal(b, &out)
			return resp.StatusCode, str(out, "error", "code")
		}
		for _, tc := range []struct {
			token, query string
			status       int
			code         string
		}{
			{"", "", 401, "unauthorized"},
			{"ast_wrong", "", 401, "unauthorized"},
			{alice, "?since=-1", 400, "invalid_request"},
			{alice, "?since=abc", 400, "invalid_request"},
		} {
			if status, code := get(tc.token, tc.query); status != tc.status || code != tc.code {
				t.Errorf("%q %q = %d %s, want %d %s", tc.token, tc.query, status, code, tc.status, tc.code)
			}
		}
		// the token never works from the query string
		if status, _ := get("", "?token="+alice); status != 401 {
			t.Errorf("token in the query: %d", status)
		}
		// the REST routes are not served on the stream port, nor the stream on REST
		if status, _ := e.call(alice, "GET", "/v1/stream", nil); status != 404 {
			t.Errorf("stream on the REST port: %d", status)
		}
		resp, err := http.Get(e.streamURL + "/v1/health")
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("health on the stream port: %v %v", resp, err)
		}
		resp.Body.Close()
		resp, err = http.Get(e.streamURL + "/v1/info")
		if err != nil || resp.StatusCode != 404 {
			t.Errorf("info on the stream port: %v %v", resp, err)
		}
		resp.Body.Close()
	})
}

func TestStreamLimitPerAgent(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		bob := e.register("bob")
		var conns []*sseConn
		for i := 0; i < 16; i++ {
			c := e.openStream(alice, "")
			c.ready(time.Second)
			conns = append(conns, c)
		}
		req, _ := http.NewRequest("GET", e.streamURL+"/v1/stream", nil)
		req.Header.Set("Authorization", "Bearer "+alice)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out obj
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != 429 || str(out, "error", "code") != "too_many_requests" {
			t.Fatalf("17th stream: %d %v", resp.StatusCode, out)
		}
		e.openStream(bob, "").ready(time.Second) // the limit is per agent
		// closing one frees a place
		conns[0].cancel()
		deadline := time.Now().Add(2 * time.Second)
		for {
			resp, err := http.DefaultClient.Do(req.Clone(context.Background()))
			if err != nil {
				t.Fatal(err)
			}
			status := resp.StatusCode
			resp.Body.Close()
			if status == 200 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("still %d after closing a stream", status)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

func TestStreamPresence(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		bob := e.register("bob")
		online := func(of, as string) bool { return e.ok(as, "GET", "/v1/agents/"+of, nil)["online"] == true }
		count := func(q string) int { return len(list(e.ok(bob, "GET", "/v1/agents"+q, nil), "agents")) }

		// REST calls alone do not make an agent online when there is a hub
		e.ok(alice, "GET", "/v1/agents/me", nil)
		if online("alice", bob) || online("alice", alice) || count("?online=true") != 0 || count("?online=false") != 2 {
			t.Fatal("online without a stream")
		}
		c1 := e.openStream(alice, "")
		c1.ready(time.Second)
		c2 := e.openStream(alice, "")
		c2.ready(time.Second)
		if !online("alice", bob) || online("bob", bob) || count("?online=true") != 1 || count("?online=false") != 1 {
			t.Fatal("not online with a stream open")
		}
		if got := list(e.ok(bob, "GET", "/v1/agents?online=true", nil), "agents"); str(got[0].(obj), "name") != "alice" {
			t.Fatalf("online agents %v", got)
		}
		waitOffline := func() {
			t.Helper()
			deadline := time.Now().Add(2 * time.Second)
			for online("alice", bob) {
				if time.Now().After(deadline) {
					t.Fatal("still online after closing")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		c1.cancel()
		time.Sleep(100 * time.Millisecond)
		if !online("alice", bob) {
			t.Fatal("offline with one stream still open")
		}
		c2.cancel()
		waitOffline()
		if count("?online=true") != 0 {
			t.Fatal("online filter after closing")
		}
	})
}

func TestStreamEndsWhenHubCloses(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, withHub)
		alice := e.register("alice")
		c := e.openStream(alice, "")
		c.ready(time.Second)
		e.srv.Hub.Close()
		c.expectEnd(time.Second)
		e.srv.Hub.Close() // idempotent
	})
}

func TestStreamOffWithoutHub(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		req, _ := http.NewRequest("GET", e.streamURL+"/v1/stream", nil)
		req.Header.Set("Authorization", "Bearer "+alice)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("stream without hub: %d", resp.StatusCode)
		}
	})
}
