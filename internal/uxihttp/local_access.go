package uxihttp

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// LocalAccessHandler applies the actual listener's trust boundary before any
// UXI route is dispatched. A configured credential enables owner authentication;
// the empty-token compatibility mode is not per-user authentication.
func LocalAccessHandler(next http.Handler, listenAddr, token string) (http.Handler, error) {
	return LocalAccessHandlerWithAutomationToken(next, listenAddr, token, "")
}

// LocalAccessHandlerWithAutomationToken permits the separately provisioned
// bearer credential on the exact aggregate route only. The owner credential
// remains mandatory for the rest of the authenticated service.
func LocalAccessHandlerWithAutomationToken(next http.Handler, listenAddr, token, automationToken string) (http.Handler, error) {
	if automationToken != "" && (token == "" || len(automationToken) < 32 || len(automationToken) > 512 || automationToken == token ||
		strings.IndexFunc(automationToken, func(r rune) bool { return r < 33 || r > 126 }) >= 0) {
		return nil, fmt.Errorf("invalid separate automation status credential")
	}
	automationDigest := sha256.Sum256([]byte(automationToken))
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid UXI listener: %w", err)
	}
	digest := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		host, requestPort, err := net.SplitHostPort(r.Host)
		ip := net.ParseIP(host)
		if err != nil || requestPort != port || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
			http.Error(w, "host not allowed", http.StatusMisdirectedRequest)
			return
		}
		// Reject browser requests from other origins before reading any body or
		// checking credentials. Do not trust forwarded host or origin headers.
		origins := r.Header.Values("Origin")
		if len(origins) > 0 {
			origin, parseErr := url.Parse(origins[0])
			if len(origins) != 1 || parseErr != nil || origin.Scheme != "http" ||
				origin.Host != r.Host || origin.User != nil || origin.Path != "" ||
				origin.RawQuery != "" || origin.Fragment != "" || origin.ForceQuery ||
				origins[0] != "http://"+r.Host {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
		}
		if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			http.Error(w, "cross-site request not allowed", http.StatusForbidden)
			return
		}
		// No owner-token fallback and no status-token access to other routes.
		if r.URL.Path == "/v1/automation/status" {
			if automationToken != "" && r.Method == http.MethodGet && len(r.Header.Values("Authorization")) == 1 {
				parts := strings.Fields(r.Header.Get("Authorization"))
				if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
					candidate := sha256.Sum256([]byte(parts[1]))
					if subtle.ConstantTimeCompare(candidate[:], automationDigest[:]) == 1 {
						next.ServeHTTP(w, r)
						return
					}
				}
			}
			http.Error(w, "automation status authentication required", http.StatusUnauthorized)
			return
		}
		if token == "" || (r.URL.Path == "/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead)) {
			next.ServeHTTP(w, r)
			return
		}
		var supplied string
		if len(r.Header.Values("Authorization")) == 1 {
			parts := strings.Fields(r.Header.Get("Authorization"))
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
				supplied = parts[1]
			} else if user, password, ok := r.BasicAuth(); ok && user == "owner" {
				supplied = password
			}
		}
		candidate := sha256.Sum256([]byte(supplied))
		if supplied == "" || subtle.ConstantTimeCompare(candidate[:], digest[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="AIFT UXI", charset="UTF-8"`)
			http.Error(w, "owner authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	}), nil
}
