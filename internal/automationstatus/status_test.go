package automationstatus

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestObserveContract(t *testing.T) {
	valid := `{"service":"aift-automation","status":{"paused":false,"jobs":{"queued":0},"last_scheduled":null}}`
	padded := func(size int) string { return valid + strings.Repeat(" ", size-len(valid)) }
	for _, tc := range []struct{ name, body, want string }{
		{"healthy", `{"service":"aift-automation","status":{"paused":false,"jobs":{"queued":2,"running":1},"last_scheduled":1}}`, "observed"},
		{"paused", `{"service":"aift-automation","status":{"paused":true,"jobs":{},"last_scheduled":0}}`, "observed"},
		{"wrong service", `{"service":"aiftd","status":{"paused":false,"jobs":{}}}`, "invalid_response"},
		{"missing paused", `{"service":"aift-automation","status":{"jobs":{}}}`, "invalid_response"},
		{"negative", `{"service":"aift-automation","status":{"paused":false,"jobs":{"queued":-1}}}`, "invalid_response"},
		{"unexpected state", `{"service":"aift-automation","status":{"paused":false,"jobs":{"private":1}}}`, "invalid_response"},
		{"malformed", "{", "invalid_response"},
		{"null count", `{"service":"aift-automation","status":{"paused":false,"jobs":{"queued":null}}}`, "invalid_response"},
		{"zero count", valid, "observed"},
		{"size limit", padded(16384), "observed"},
		{"oversized", padded(16385), "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
					t.Error("unexpected request")
				}
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			got := Observe(context.Background(), s.URL)
			if got.State != tc.want || got.IdentityVerified {
				t.Fatalf("unexpected snapshot: %+v", got)
			}
			if tc.want == "observed" && got.Paused == nil {
				t.Fatal("missing observed paused state")
			}
			if tc.name == "zero count" || tc.name == "size limit" {
				if count, ok := got.Jobs["queued"]; !ok || count != 0 || got.LastScheduled != nil {
					t.Fatalf("explicit zero or null schedule lost: %+v", got)
				}
			}
		})
	}
}

func TestRejectConfiguration(t *testing.T) {
	for _, raw := range []string{"http://localhost:8787", "http://192.168.0.1:8787",
		"https://127.0.0.1:8787", "http://127.0.0.1:8787/api/jobs",
		"http://user@127.0.0.1:8787", "http://127.0.0.1:8787?x=1", "http://127.0.0.1:8787#x",
		"http://127.0.0.1", "http://127.0.0.1:0"} {
		if got := Observe(context.Background(), raw); got.State != "invalid_configuration" {
			t.Fatalf("%q: %+v", raw, got)
		}
	}
	if got := Observe(context.Background(), ""); got.State != "not_configured" {
		t.Fatal(got)
	}
}

func TestNoRedirectAndUnavailable(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer target.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	if got := Observe(context.Background(), s.URL); got.State != "unavailable" || hits != 0 {
		t.Fatalf("redirect followed or accepted: %+v hits=%d", got, hits)
	}
	s.Close()
	if got := Observe(context.Background(), s.URL); got.State != "unavailable" {
		t.Fatal(got)
	}
}

func TestCancellation(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := Observe(ctx, s.URL); got.State != "unavailable" {
		t.Fatal(got)
	}
}
