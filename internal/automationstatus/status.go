// Package automationstatus observes the existing worker without granting execution authority.
package automationstatus

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Snapshot is deliberately aggregate-only: no job payloads, repository names or credentials.
type Snapshot struct {
	State            string           `json:"state"`
	Paused           *bool            `json:"paused,omitempty"`
	Jobs             map[string]int64 `json:"jobs,omitempty"`
	LastScheduled    *float64         `json:"last_scheduled,omitempty"`
	IdentityVerified bool             `json:"identity_verified"`
}

func endpoint(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" {
		return "", false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/healthz", true
}

// Observe performs a fresh bounded GET. A response is not proof of App identity,
// execution acceptance or production readiness. No proxy or redirect is allowed.
func Observe(ctx context.Context, raw string) Snapshot {
	if raw == "" {
		return Snapshot{State: "not_configured"}
	}
	target, ok := endpoint(raw)
	if !ok {
		return Snapshot{State: "invalid_configuration"}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Snapshot{State: "invalid_configuration"}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Snapshot{State: "unavailable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Snapshot{State: "unavailable"}
	}
	const max = 16 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil || len(body) > max {
		return Snapshot{State: "invalid_response"}
	}
	var wire struct {
		Service string `json:"service"`
		Status  struct {
			Paused        *bool             `json:"paused"`
			Jobs          map[string]*int64 `json:"jobs"`
			LastScheduled *float64          `json:"last_scheduled"`
		} `json:"status"`
	}
	if json.Unmarshal(body, &wire) != nil || wire.Service != "aift-automation" ||
		wire.Status.Paused == nil || wire.Status.Jobs == nil {
		return Snapshot{State: "invalid_response"}
	}
	jobs := make(map[string]int64, len(wire.Status.Jobs))
	for state, count := range wire.Status.Jobs {
		switch state {
		case "queued", "retry", "running", "done", "dead":
		default:
			return Snapshot{State: "invalid_response"}
		}
		if count == nil || *count < 0 {
			return Snapshot{State: "invalid_response"}
		}
		jobs[state] = *count
	}
	if wire.Status.LastScheduled != nil && *wire.Status.LastScheduled < 0 {
		return Snapshot{State: "invalid_response"}
	}
	return Snapshot{State: "observed", Paused: wire.Status.Paused, Jobs: jobs,
		LastScheduled: wire.Status.LastScheduled}
}
