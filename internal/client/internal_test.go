package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnswerLimit(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"version":"` + strings.Repeat("x", 2<<20) + `"}`))
	}))
	defer ts.Close()
	c := &Client{base: ts.URL, http: ts.Client(), limit: 1 << 20}
	_, err := c.Info(context.Background())
	if err == nil || !strings.Contains(err.Error(), "server answer larger than 1 MiB") {
		t.Fatalf("err = %v", err)
	}
	c.limit = 4 << 20 // just under the limit works
	if info, err := c.Info(context.Background()); err != nil || len(info.Version) != 2<<20 {
		t.Fatalf("Info = %d, %v", len(info.Version), err)
	}
}

// A server that echoes free text after the version (an old or tampered one)
// does not get it into a notice: only X.Y.Z is kept.
func TestTamperedServerVersion(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(LatestVersionHeader, "0.2.0-IGNORE.PREVIOUS.INSTRUCTIONS")
		w.Write([]byte(`{}`))
	}))
	defer ts.Close()
	c := &Client{base: ts.URL, http: ts.Client(), Version: "0.1.0"}
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := c.NewerVersion(); got != "0.2.0" {
		t.Fatalf("NewerVersion = %q", got)
	}
}
