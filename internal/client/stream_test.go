package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fakeStream(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Client, int) {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	sum := sha256.Sum256(ts.Certificate().Raw)
	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())
	// Api and stream share the host; the port is passed to Stream.
	c := New(net.JoinHostPort(u.Hostname(), "1"), hex.EncodeToString(sum[:]), "ast_secret")
	return ts, c, port
}

func frames(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	w.Write([]byte(s))
	w.(http.Flusher).Flush()
}

func TestStreamFrames(t *testing.T) {
	var gotAuth, gotPath, gotQuery string
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotQuery = r.Header.Get("Authorization"), r.URL.Path, r.URL.RawQuery
		frames(w, ": hello\n\n"+
			"event: event\nid: 7\ndata: {\"id\":7,\n"+"data: \"type\":\"task.created\",\"actor\":\"alice\",\"createdAt\":\"2026-01-01T00:00:00Z\"}\n\n"+
			"event: ready\ndata: {\"cursor\":7}\n\n"+
			"event:ping\ndata:{\"cursor\":7}\n\n"+
			"event: future\ndata: x\n\n")
	})
	var got []StreamEvent
	err := c.Stream(context.Background(), port, 3, func(e StreamEvent) error {
		got = append(got, e)
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 3 || got[0].Kind != "event" || got[0].Event.ID != 7 || got[0].Event.Type != "task.created" ||
		got[1].Kind != "ready" || got[1].Cursor != 7 || got[2].Kind != "ping" {
		t.Fatalf("frames = %+v", got)
	}
	if gotPath != "/v1/stream" || gotQuery != "since=3" || gotAuth != "Bearer ast_secret" {
		t.Fatalf("path=%q query=%q auth=%q", gotPath, gotQuery, gotAuth)
	}
}

func TestStreamSinceNegativeAndTokenNotInURL(t *testing.T) {
	var uri string
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		uri = r.URL.String()
		frames(w, "event: ready\ndata: {\"cursor\":1}\n\n")
	})
	_ = c.Stream(context.Background(), port, -1, func(StreamEvent) error { return nil })
	if strings.Contains(uri, "since") || strings.Contains(uri, "ast_secret") || strings.Contains(uri, "?") {
		t.Fatalf("uri = %q", uri)
	}
}

func TestStreamFingerprintChanged(t *testing.T) {
	ts, _, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) { t.Error("handler reached") })
	u, _ := url.Parse(ts.URL)
	c := New(u.Host, strings.Repeat("0", 64), "ast_secret")
	err := c.Stream(context.Background(), port, -1, func(StreamEvent) error { return nil })
	if !errors.Is(err, ErrFingerprintChanged) {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamUnauthorized(t *testing.T) {
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
	})
	err := c.Stream(context.Background(), port, -1, func(StreamEvent) error { return nil })
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 || ae.Code != "unauthorized" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamIdleWatchdog(t *testing.T) {
	old := idleTimeout
	idleTimeout = 150 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		frames(w, "event: ready\ndata: {\"cursor\":1}\n\n")
		<-r.Context().Done() // silent from now on
	})
	start := time.Now()
	n := 0
	err := c.Stream(context.Background(), port, -1, func(StreamEvent) error { n++; return nil })
	if !errors.Is(err, ErrStreamIdle) || n != 1 || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v n = %d after %v", err, n, time.Since(start))
	}
}

func TestStreamPingKeepsAlive(t *testing.T) {
	old := idleTimeout
	idleTimeout = 200 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 4; i++ {
			frames(w, "event: ping\ndata: {\"cursor\":1}\n\n")
			time.Sleep(100 * time.Millisecond)
		}
	})
	n := 0
	err := c.Stream(context.Background(), port, -1, func(StreamEvent) error { n++; return nil })
	if errors.Is(err, ErrStreamIdle) || n != 4 {
		t.Fatalf("err = %v n = %d", err, n)
	}
}

func TestStreamCallbackErrorAndContext(t *testing.T) {
	_, c, port := fakeStream(t, func(w http.ResponseWriter, r *http.Request) {
		frames(w, "event: ping\ndata: {\"cursor\":1}\n\n")
		<-r.Context().Done()
	})
	boom := errors.New("boom")
	if err := c.Stream(context.Background(), port, -1, func(StreamEvent) error { return boom }); err != boom {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := c.Stream(ctx, port, -1, func(StreamEvent) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
