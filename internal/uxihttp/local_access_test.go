package uxihttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalAccessHandler(t *testing.T) {
	for _, tc := range []struct {
		name, host, origin, fetchSite, auth, path string
		want                                      int
	}{
		{"health", "127.0.0.1:8787", "", "", "", "/health", 204},
		{"missing", "127.0.0.1:8787", "", "", "", "/v1/sessions", 401},
		{"bearer", "127.0.0.1:8787", "", "", "Bearer test-token", "/v1/sessions", 204},
		{"basic", "localhost:8787", "http://localhost:8787", "same-origin", "Basic b3duZXI6dGVzdC10b2tlbg==", "/", 204},
		{"wrong", "127.0.0.1:8787", "", "", "Bearer other", "/v1/sessions", 401},
		{"rebind", "evil.test:8787", "", "", "Bearer test-token", "/v1/sessions", 421},
		{"wrong port", "localhost:8080", "", "", "", "/health", 421},
		{"cross origin", "localhost:8787", "https://evil.test", "", "Bearer test-token", "/v1/sessions", 403},
		{"other loopback port", "localhost:8787", "http://localhost:8080", "", "Bearer test-token", "/v1/sessions", 403},
		{"cross site", "localhost:8787", "", "cross-site", "Bearer test-token", "/v1/sessions", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := LocalAccessHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}), "127.0.0.1:8787", "test-token")
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+tc.path, nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("got %d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestLocalCompatibilityStillRejectsCrossOrigin(t *testing.T) {
	h, err := LocalAccessHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "127.0.0.1:8787", "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/v1/sessions", nil)
	req.Header.Set("Origin", "https://evil.test")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("got %d", rr.Code)
	}
}
