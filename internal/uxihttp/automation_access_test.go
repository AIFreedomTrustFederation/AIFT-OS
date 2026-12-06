package uxihttp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAutomationStatusRequiresSeparateAuthentication(t *testing.T) {
	secret := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, path, method, statusToken, supplied, origin string
		want                                              int
	}{
		{"disabled", "/v1/automation/status", "GET", "", "Bearer " + secret, "", 401},
		{"missing token", "/v1/automation/status", "GET", secret, "", "", 401},
		{"owner not accepted", "/v1/automation/status", "GET", secret, "Bearer owner-secret", "", 401},
		{"correct token", "/v1/automation/status", "GET", secret, "Bearer " + secret, "", 200},
		{"mutation denied", "/v1/automation/status", "POST", secret, "Bearer " + secret, "", 401},
		{"other route denied", "/v1/system", "GET", secret, "Bearer " + secret, "", 401},
		{"owner preserved", "/v1/system", "GET", secret, "Bearer owner-secret", "", 200},
		{"cross-origin", "/v1/automation/status", "GET", secret, "Bearer " + secret, "https://example.org", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := LocalAccessHandlerWithAutomationToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), "127.0.0.1:8787", "owner-secret", tc.statusToken)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(tc.method, "http://127.0.0.1:8787"+tc.path, nil)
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
	for _, tc := range [][2]string{{"", secret}, {secret, secret}, {"owner", "short"}, {"owner", secret + "\n"}} {
		if _, err := LocalAccessHandlerWithAutomationToken(http.NotFoundHandler(), "127.0.0.1:8787", tc[0], tc[1]); err == nil {
			t.Fatal("unsafe credential configuration accepted")
		}
	}
}
