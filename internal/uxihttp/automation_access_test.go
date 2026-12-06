package uxihttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAutomationStatusRequiresOwnerAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name, token, supplied, origin string
		want                          int
	}{
		{"compatibility denied", "", "", "", 401},
		{"missing token", "owner-secret", "", "", 401},
		{"wrong token", "owner-secret", "Bearer wrong", "", 401},
		{"correct token", "owner-secret", "Bearer owner-secret", "", 200},
		{"cross-origin", "owner-secret", "Bearer owner-secret", "https://example.org", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := LocalAccessHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), "127.0.0.1:8787", tc.token)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("GET", "http://127.0.0.1:8787/v1/automation/status", nil)
			if tc.supplied != "" {
				r.Header.Set("Authorization", tc.supplied)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}
