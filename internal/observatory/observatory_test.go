package observatory

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

type apiServer struct {
	srv *Server
	ts  *httptest.Server
}

func newAPIServer(t *testing.T, publicOnly bool, policy time.Duration) *apiServer {
	t.Helper()
	dir := t.TempDir()
	store, err := nervous.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	now := time.Now().UTC()
	register := func(id string) {
		if err := store.RegisterNode(nervous.Node{
			ID:           id,
			KeyID:        strings.Repeat("a", 64),
			Capabilities: []nervous.Capability{{Name: "compute", Version: "1.0.0"}},
		}, now); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	register("node-alpha")
	register("node-beta")

	seqs := map[string]uint64{}
	publish := func(id, source, topic, classification string, visibility nervous.Visibility, payload string) {
		seqs[source]++
		event := nervous.Envelope{
			ID:              id,
			Schema:          nervous.EventSchema,
			Topic:           topic,
			Kind:            "objective." + strings.Split(id, "-")[0],
			Source:          source,
			SourceSeq:       seqs[source],
			Contract:        "aift.event.objective.v1",
			ContractVersion: 1,
			Classification:  nervous.Classification(classification),
			Visibility:      visibility,
			OccurredAt:      now,
			ReceivedAt:      now,
			Payload:         json.RawMessage(payload),
		}
		if _, err := store.Publish(event, now); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
	}
	publish("evt-1", "node-alpha", "cortex.objective.submitted", "verified", nervous.VisibilityPublic, `{"prompt":"PUBLIC_SECRET"}`)
	publish("evt-2", "node-alpha", "cortex.objective.submitted", "verified", nervous.VisibilityPrivate, `{"prompt":"PRIVATE_SECRET"}`)
	publish("evt-3", "node-beta", "cortex.objective.approved", "proposed", nervous.VisibilityOrganization, `{"prompt":"ORG_SECRET"}`)
	publish("evt-4", "node-beta", "cortex.objective.submitted", "simulated", nervous.VisibilityPublic, `{"prompt":"PUBLIC_SECRET_2"}`)
	if err := store.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	srv, err := New(Config{StoreDir: dir, Policy: policy, PublicOnly: publicOnly, OperatorToken: "test-operator"})
	if err != nil {
		t.Fatalf("new observatory: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = srv.Close()
	})
	return &apiServer{srv: srv, ts: ts}
}

func getJSON(t *testing.T, ts *httptest.Server, path string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatalf("request %s: %v", path, err)
	}
	req.Header.Set("Authorization", "Bearer test-operator")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, resp.StatusCode)
	}
	var value map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return value
}

func TestObservatoryPaginationIsStableAndComplete(t *testing.T) {
	api := newAPIServer(t, false, time.Hour)
	seen := map[string]bool{}
	collection := 0
	cursor := ""
	for {
		path := "/v1/observations?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		body := getJSON(t, api.ts, path)
		observations := body["observations"].([]any)
		collection += len(observations)
		for _, raw := range observations {
			observation := raw.(map[string]any)
			id := observation["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate observation %s across pages", id)
			}
			seen[id] = true
		}
		next, _ := body["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
		if collection > 100 {
			t.Fatalf("pagination did not terminate")
		}
	}
	if collection != 4 {
		t.Fatalf("collected %d observations, want 4", collection)
	}
	if len(seen) != 4 {
		t.Fatalf("unique observations = %d, want 4", len(seen))
	}
	// Cursor is the base64url of the last operator observation id.
	first := getJSON(t, api.ts, "/v1/observations?limit=1")
	firstID := first["observations"].([]any)[0].(map[string]any)["id"].(string)
	encoded := base64.RawURLEncoding.EncodeToString([]byte(firstID))
	if got := first["next_cursor"].(string); got != encoded {
		t.Fatalf("next cursor = %q, want %q", got, encoded)
	}
}

func TestObservatoryBoundedLimitsAndCursors(t *testing.T) {
	api := newAPIServer(t, false, time.Hour)
	for _, path := range []string{"/v1/observations?limit=201", "/v1/observations?limit=-1", "/v1/observations?cursor=!!!not-base64!!!"} {
		req, err := http.NewRequest(http.MethodGet, api.ts.URL+path, nil)
		if err != nil {
			t.Fatalf("request %s: %v", path, err)
		}
		req.Header.Set("Authorization", "Bearer test-operator")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET %s: status = %d, want 400", path, resp.StatusCode)
		}
	}
}

func TestPublicProjectionRedactsAndFilters(t *testing.T) {
	api := newAPIServer(t, false, time.Hour)
	body := getJSON(t, api.ts, "/v1/public/observations?limit=100")
	observations := body["observations"].([]any)
	if len(observations) != 2 {
		t.Fatalf("public observations = %d, want 2", len(observations))
	}
	encoded := mustJSON(t, body)
	for _, forbidden := range []string{"PUBLIC_SECRET", "PRIVATE_SECRET", "ORG_SECRET", "node-alpha", "node-beta", "job-", `"subject`} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("public projection leaked %q", forbidden)
		}
	}
	for _, raw := range observations {
		observation := raw.(map[string]any)
		id := observation["id"].(string)
		if len(id) != 32 {
			t.Fatalf("public id %q is not a 32-hex token", id)
		}
		if observation["source"] != nil || observation["subject"] != nil {
			t.Fatalf("public observation contains identifiers: %v", observation)
		}
	}
	summary := body["summary"].(map[string]any)
	if summary["events"].(float64) != 2 {
		t.Fatalf("public summary events = %v, want 2", summary["events"])
	}
	operatorSummary := getJSON(t, api.ts, "/v1/summary")
	operatorEvents := operatorSummary["summary"].(map[string]any)["events"].(float64)
	if operatorEvents != 4 {
		t.Fatalf("operator summary events = %v, want 4", operatorEvents)
	}
}

func TestObservatoryFiltersAndStatus(t *testing.T) {
	api := newAPIServer(t, false, time.Hour)
	topic := getJSON(t, api.ts, "/v1/observations?topic=cortex.objective.*&limit=100")
	if got := len(topic["observations"].([]any)); got != 4 {
		t.Fatalf("topic prefix observations = %d, want 4", got)
	}
	classified := getJSON(t, api.ts, "/v1/observations?classification=verified&limit=100")
	if got := len(classified["observations"].([]any)); got != 2 {
		t.Fatalf("verified observations = %d, want 2", got)
	}
	source := getJSON(t, api.ts, "/v1/observations?source=node-beta&limit=100")
	if got := len(source["observations"].([]any)); got != 2 {
		t.Fatalf("node-beta observations = %d, want 2", got)
	}
	status := getJSON(t, api.ts, "/v1/status")
	verify := status["verify"].(map[string]any)
	if verify["status"] != "ok" {
		t.Fatalf("verify status = %v, want ok", verify["status"])
	}
	if status["public_only"] != false {
		t.Fatalf("status public_only = %v, want false", status["public_only"])
	}
}

func TestPublicOnlyModeHidesOperatorRoutes(t *testing.T) {
	api := newAPIServer(t, true, time.Hour)
	for _, path := range []string{"/v1/observations", "/v1/summary", "/v1/status"} {
		req, err := http.NewRequest(http.MethodGet, api.ts.URL+path, nil)
		if err != nil {
			t.Fatalf("request %s: %v", path, err)
		}
		req.Header.Set("Authorization", "Bearer test-operator")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s: status = %d, want 404", path, resp.StatusCode)
		}
	}
	// Operator routes are not merely hidden: without a token they are refused.
	resp, err := http.Get(api.ts.URL + "/v1/observations")
	if err != nil {
		t.Fatalf("GET no token: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET no token: status = %d, want 401", resp.StatusCode)
	}
	public := getJSON(t, api.ts, "/v1/public/observations?limit=100")
	if got := len(public["observations"].([]any)); got != 2 {
		t.Fatalf("public observations = %d, want 2", got)
	}
}

func TestStaleFilterUsesBrokerReceiptTime(t *testing.T) {
	// A one-nanosecond policy makes every stored event stale; ordering and
	// freshness must come from broker receipt, not producer clocks.
	api := newAPIServer(t, false, time.Nanosecond)
	stale := getJSON(t, api.ts, "/v1/observations?stale_only=true&limit=100")
	if got := len(stale["observations"].([]any)); got != 4 {
		t.Fatalf("stale observations = %d, want 4", got)
	}
	fresh := getJSON(t, api.ts, "/v1/observations?stale_only=false&limit=100")
	if got := len(fresh["observations"].([]any)); got != 4 {
		t.Fatalf("stale_only=false is unfiltered and returned %d, want 4", got)
	}
	steady := newAPIServer(t, false, time.Hour)
	nonStale := getJSON(t, steady.ts, "/v1/observations?stale_only=true&limit=100")
	if got := len(nonStale["observations"].([]any)); got != 0 {
		t.Fatalf("stale observations under a 24h policy = %d, want 0", got)
	}
}

func TestObservatoryOperatorTokenRequired(t *testing.T) {
	api := newAPIServer(t, false, time.Hour)
	resp, err := http.Get(api.ts.URL + "/v1/observations?limit=1")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", resp.StatusCode)
	}
	req, err := http.NewRequest(http.MethodGet, api.ts.URL+"/v1/observations?limit=1", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET wrong token: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d, want 401", resp.StatusCode)
	}
	// Public endpoints remain readable without the operator token.
	resp, err = http.Get(api.ts.URL + "/v1/public/observations?limit=1")
	if err != nil {
		t.Fatalf("GET public: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("public without token: status = %d, want 200", resp.StatusCode)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}
