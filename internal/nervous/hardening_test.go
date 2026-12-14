package nervous

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newPlainStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.RegisterNode(Node{
		ID:           "node-alpha",
		KeyID:        testKeyID(1),
		Capabilities: []Capability{{Name: "compute", Version: "1.0.0"}},
	}, testBase); err != nil {
		t.Fatalf("RegisterNode: %v", err)
	}
	return s
}

func newVerifierStore(t *testing.T) (*Store, string) {
	t.Helper()
	s := newPlainStore(t)
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("verifier key: %v", err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		t.Fatalf("marshal verifier key: %v", err)
	}
	keySum := sha256.Sum256(publicDER)
	verifierKey := hex.EncodeToString(keySum[:])
	s.attestationSignHook = func(input AttestationInput) (AttestationInput, error) {
		input.PublicKey = publicDER
		digest, err := hex.DecodeString(input.EventDigest)
		if err != nil {
			return input, err
		}
		signature, err := ecdsa.SignASN1(rand.Reader, privateKey, digest)
		if err != nil {
			return input, err
		}
		input.Signature = signature
		return input, nil
	}
	if err := s.RegisterNode(Node{
		ID:    "verifier-a",
		KeyID: verifierKey,
		Capabilities: []Capability{
			{Name: "verify", Version: "1.0.0"},
			{Name: "verification", Version: "1.0.0"},
		},
	}, testBase.Add(time.Minute)); err != nil {
		t.Fatalf("RegisterNode verifier: %v", err)
	}
	return s, verifierKey
}

func TestExclusiveStoreLock(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer first.Close()
	if _, err := Open(dir); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("second Open = %v, want ErrStoreLocked", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	second, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after close: %v", err)
	}
	second.Close()
}

func TestDeadLetterReleasesMailboxCapacity(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if err := s.RegisterNode(Node{ID: "node-alpha", KeyID: testKeyID(1), Capabilities: []Capability{{Name: "compute", Version: "1.0.0"}}}, testBase); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "tiny", MaxPending: 1, MaxAttempts: 2}, testBase); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	mustPublish(t, s, testEnvelope("cap-1", "node-alpha", 1, `{}`), testBase)
	deliveries, err := s.Deliver("tiny", 10, testBase.Add(time.Minute))
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("deliver = %d, %v", len(deliveries), err)
	}
	if _, err := s.Nack("tiny", deliveries[0].EventID, "first failure", testBase.Add(time.Minute+time.Second)); err != nil {
		t.Fatalf("nack 1: %v", err)
	}
	if _, err := s.Nack("tiny", deliveries[0].EventID, "second failure", testBase.Add(time.Minute+2*time.Second)); err != nil {
		t.Fatalf("nack 2: %v", err)
	}
	summary, err := s.Summary(testBase.Add(time.Minute + 3*time.Second))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 0 {
		t.Fatalf("pending after dead letter = %d, want 0", summary.Pending)
	}
	if summary.DeadLetters != 1 {
		t.Fatalf("dead letters = %d, want 1", summary.DeadLetters)
	}

	// Capacity was released: a new event can be enqueued for the same subscriber.
	mustPublish(t, s, testEnvelope("cap-2", "node-alpha", 2, `{}`), testBase.Add(2*time.Minute))
	summary, err = s.Summary(testBase.Add(3 * time.Minute))
	if err != nil {
		t.Fatalf("summary after publish: %v", err)
	}
	if summary.Pending != 1 || summary.Events != 2 {
		t.Fatalf("summary = %+v, want 1 pending and 2 events", summary)
	}
}

func TestAckFailureKeepsStateConsistent(t *testing.T) {
	s := newTestStore(t)
	e := mustPublish(t, s, testEnvelope("ack-fail-1", "node-alpha", 1, `{}`), testBase)
	deliveries, err := s.Deliver("worker-a", 10, testBase)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("deliver = %d, %v", len(deliveries), err)
	}

	s.appendHook = func(name string) error {
		if name == "deliveries.jsonl" {
			return errors.New("simulated disk full")
		}
		return nil
	}
	if err := s.Ack("worker-a", e.ID, testBase.Add(time.Minute)); err == nil {
		t.Fatalf("Ack succeeded despite append failure")
	}
	s.appendHook = nil

	stillPending, err := s.Deliver("worker-a", 10, testBase.Add(2*time.Minute))
	if err != nil || len(stillPending) != 1 || stillPending[0].State != statePending {
		t.Fatalf("delivery changed after failed ack: %+v, %v", stillPending, err)
	}
	summary, err := s.Summary(testBase.Add(2 * time.Minute))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 1 {
		t.Fatalf("pending after failed ack = %d, want 1", summary.Pending)
	}
	if err := s.Ack("worker-a", e.ID, testBase.Add(3*time.Minute)); err != nil {
		t.Fatalf("retry Ack: %v", err)
	}
}

func TestNackFailureKeepsStateConsistent(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Subscribe(Subscription{ID: "flaky2", MaxPending: 16, MaxAttempts: 3}, testBase); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	e := mustPublish(t, s, testEnvelope("nack-fail-1", "node-alpha", 1, `{}`), testBase)
	deliveries, err := s.Deliver("flaky2", 10, testBase)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("deliver = %d, %v", len(deliveries), err)
	}

	s.appendHook = func(name string) error {
		if name == "deliveries.jsonl" {
			return errors.New("simulated disk full")
		}
		return nil
	}
	if _, err := s.Nack("flaky2", e.ID, "failure", testBase.Add(time.Minute)); err == nil {
		t.Fatalf("Nack succeeded despite append failure")
	}
	s.appendHook = nil

	stillPending, err := s.Deliver("flaky2", 10, testBase.Add(2*time.Minute))
	if err != nil || len(stillPending) != 1 || stillPending[0].Attempts != 0 || stillPending[0].State != statePending {
		t.Fatalf("delivery changed after failed nack: %+v, %v", stillPending, err)
	}
	if _, err := s.Nack("flaky2", e.ID, "retry", testBase.Add(3*time.Minute)); err != nil {
		t.Fatalf("retry Nack: %v", err)
	}
}

func TestRevokeFailureKeepsStateConsistent(t *testing.T) {
	s := newTestStore(t)
	s.writeHook = func(path string) error {
		if strings.HasSuffix(path, "nodes.json") {
			return errors.New("simulated disk full")
		}
		return nil
	}
	if err := s.RevokeNode("node-beta", testBase); err == nil {
		t.Fatalf("RevokeNode succeeded despite write failure")
	}
	s.writeHook = nil

	nodes, err := s.ListNodes()
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	for _, n := range nodes {
		if n.ID == "node-beta" && n.Status != "active" {
			t.Fatalf("node-beta revoked after failed write: %+v", n)
		}
	}
	if err := s.RevokeNode("node-beta", testBase.Add(time.Minute)); err != nil {
		t.Fatalf("retry revoke: %v", err)
	}
	nodes, _ = s.ListNodes()
	for _, n := range nodes {
		if n.ID == "node-beta" && n.Status != "revoked" {
			t.Fatalf("node-beta not revoked after retry: %+v", n)
		}
	}
}

func TestVisibilityScopesRouteSelectively(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()
	subs := []Subscription{
		{ID: "public-a", MaxPending: 64, MaxAttempts: 3, Topics: []string{"events.public.*"}, Visibilities: []Visibility{VisibilityPublic}},
		{ID: "private-b", MaxPending: 64, MaxAttempts: 3, Topics: []string{"events.*"}, Visibilities: []Visibility{VisibilityPrivate}},
		{ID: "org-c", MaxPending: 64, MaxAttempts: 3, Topics: []string{"events.org.*"}, Visibilities: []Visibility{VisibilityOrganization}},
	}
	for _, sub := range subs {
		if _, err := s.Subscribe(sub, testBase); err != nil {
			t.Fatalf("subscribe %s: %v", sub.ID, err)
		}
	}

	cases := []struct {
		seq        uint64
		topic      string
		visibility Visibility
		want       []string
	}{
		{1, "events.public.one", VisibilityPublic, []string{"public-a"}},
		{2, "events.private.one", VisibilityPrivate, []string{"private-b"}},
		{3, "events.private.two", VisibilityPublic, nil},
		{4, "events.public.three", VisibilityPrivate, []string{"private-b"}},
		{5, "events.org.one", VisibilityOrganization, []string{"org-c"}},
	}
	for _, tc := range cases {
		e := testEnvelope(fmt.Sprintf("scope-%d", tc.seq), "node-alpha", tc.seq, `{}`)
		e.Topic = tc.topic
		e.Visibility = tc.visibility
		stored, err := s.Publish(e, testBase.Add(time.Duration(tc.seq)*time.Minute))
		if err != nil {
			t.Fatalf("publish %d: %v", tc.seq, err)
		}
		if len(stored.Subscribers) != len(tc.want) {
			t.Fatalf("seq %d subscribers = %v, want %v", tc.seq, stored.Subscribers, tc.want)
		}
		for i := range tc.want {
			if stored.Subscribers[i] != tc.want[i] {
				t.Fatalf("seq %d subscribers = %v, want %v", tc.seq, stored.Subscribers, tc.want)
			}
		}
	}
}

func TestPublicProjectionRedactsIdentifiers(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()

	public := testEnvelope("pub-secret", "node-alpha", 1, `{"prompt":"TOP_SECRET_PAYLOAD"}`)
	public.Visibility = VisibilityPublic
	public.Subject = "job-secret"
	public.CorrelationID = "corr-secret"
	mustPublish(t, s, public, testBase)

	private := testEnvelope("priv-secret", "node-alpha", 2, `{"prompt":"PRIVATE_PAYLOAD"}`)
	private.Visibility = VisibilityPrivate
	private.Subject = "private-job"
	mustPublish(t, s, private, testBase.Add(time.Minute))

	published, err := s.ObservePublic(testBase.Add(2*time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("ObservePublic: %v", err)
	}
	if len(published.Observations) != 1 || published.Observations[0].ID == "pub-secret" || len(published.Observations[0].ID) != 32 {
		t.Fatalf("public observations = %+v", published.Observations)
	}
	encoded, _ := json.Marshal(published)
	for _, forbidden := range []string{"node-alpha", "job-secret", "corr-secret", "TOP_SECRET_PAYLOAD", "PRIVATE_PAYLOAD", `"source"`, "private-job"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("public projection leaked %q: %s", forbidden, encoded)
		}
	}
	if published.Summary.Events != 1 || published.Summary.Classifications["verified"] != 1 {
		t.Fatalf("public summary = %+v", published.Summary)
	}

	all, _, err := s.Observe(testBase.Add(2*time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("full observations = %d, want 2", len(all))
	}
	visibilities := map[string]string{}
	for _, o := range all {
		visibilities[o.ID] = o.Visibility
	}
	if visibilities["pub-secret"] != string(VisibilityPublic) || visibilities["priv-secret"] != string(VisibilityPrivate) {
		t.Fatalf("visibility not recorded: %+v", visibilities)
	}
}

func TestAttestationSeparatesEvidenceFromClaim(t *testing.T) {
	s, verifierKey := newVerifierStore(t)
	defer s.Close()

	e := testEnvelope("attest-1", "node-alpha", 1, `{"verified":true}`)
	e.Visibility = VisibilityPublic
	e.Classification = ClassificationVerified
	stored := mustPublish(t, s, e, testBase)
	digest := eventContentDigest(&e)

	observations, _, err := s.Observe(testBase.Add(time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if len(observations) != 1 {
		t.Fatalf("observations = %d", len(observations))
	}
	if observations[0].Evidence != EvidenceProducerDeclared || observations[0].Attestations != 0 {
		t.Fatalf("evidence before attestation = %q/%d", observations[0].Evidence, observations[0].Attestations)
	}

	att, err := s.RecordAttestation(AttestationInput{
		ID:            "att-1",
		EventID:       stored.ID,
		VerifierNode:  "verifier-a",
		VerifierKeyID: verifierKey,
		Method:        attestationMethodDigest,
		EventDigest:   digest,
		ObservedAt:    testBase.Add(2 * time.Minute),
	}, testBase.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("RecordAttestation: %v", err)
	}
	if att.ID != "att-1" {
		t.Fatalf("attestation = %+v", att)
	}

	observations, _, err = s.Observe(testBase.Add(3*time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("observe after attestation: %v", err)
	}
	if observations[0].Evidence != EvidenceIndependent || observations[0].Attestations != 1 {
		t.Fatalf("evidence after attestation = %q/%d", observations[0].Evidence, observations[0].Attestations)
	}
	summary, err := s.Summary(testBase.Add(3 * time.Minute))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Evidence[EvidenceIndependent] != 1 || summary.Evidence[EvidenceProducerDeclared] != 0 {
		t.Fatalf("summary evidence = %+v", summary.Evidence)
	}

	if _, err := s.RecordAttestation(AttestationInput{
		ID: "att-bad", EventID: stored.ID, VerifierNode: "verifier-a",
		VerifierKeyID: verifierKey, Method: attestationMethodDigest,
		EventDigest: strings.Repeat("0", 64), ObservedAt: testBase,
	}, testBase); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("bad digest = %v, want ErrDigestMismatch", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{
		ID: "att-unverified", EventID: stored.ID, VerifierNode: "node-alpha",
		VerifierKeyID: testKeyID(1), Method: attestationMethodDigest,
		EventDigest: digest, ObservedAt: testBase,
	}, testBase); !errors.Is(err, ErrVerifierInvalid) {
		t.Fatalf("non-verifier = %v, want ErrVerifierInvalid", err)
	}
	if err := s.RevokeNode("verifier-a", testBase.Add(4*time.Minute)); err != nil {
		t.Fatalf("revoke verifier: %v", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{
		ID: "att-revoked", EventID: stored.ID, VerifierNode: "verifier-a",
		VerifierKeyID: verifierKey, Method: attestationMethodDigest,
		EventDigest: digest, ObservedAt: testBase.Add(5 * time.Minute),
	}, testBase.Add(5*time.Minute)); !errors.Is(err, ErrVerifierInvalid) {
		t.Fatalf("revoked verifier = %v, want ErrVerifierInvalid", err)
	}
}

func TestRetentionReport(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()
	mustPublish(t, s, testEnvelope("ret-1", "node-alpha", 1, `{}`), testBase)
	mustPublish(t, s, testEnvelope("ret-2", "node-alpha", 2, `{}`), testBase.Add(2*time.Hour))

	report := s.RetentionReport(testBase.Add(3*time.Hour), RetentionPolicy{MaxAge: time.Hour, MaxEvents: 1})
	if report.OlderThanMaxAge != 1 {
		t.Fatalf("older than max age = %d, want 1", report.OlderThanMaxAge)
	}
	if report.OverMaxEvents != 1 {
		t.Fatalf("over max events = %d, want 1", report.OverMaxEvents)
	}
	if report.Events != 2 {
		t.Fatalf("events = %d, want 2", report.Events)
	}
}

func TestBackupVerifyRestore(t *testing.T) {
	s := newPlainStore(t)
	if _, err := s.Subscribe(Subscription{ID: "worker-a", MaxPending: 16, MaxAttempts: 3}, testBase); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	mustPublish(t, s, testEnvelope("bak-1", "node-alpha", 1, `{}`), testBase)
	mustPublish(t, s, testEnvelope("bak-2", "node-alpha", 2, `{}`), testBase.Add(time.Minute))
	deliveries, err := s.Deliver("worker-a", 10, testBase.Add(2*time.Minute))
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("deliver = %d, %v", len(deliveries), err)
	}
	if err := s.Ack("worker-a", deliveries[0].EventID, testBase.Add(3*time.Minute)); err != nil {
		t.Fatalf("ack: %v", err)
	}

	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(s, backupDir); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if _, err := VerifyBackup(backupDir); err != nil {
		t.Fatalf("VerifyBackup: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	restored, err := RestoreBackup(backupDir, filepath.Join(t.TempDir(), "restored"))
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	summary, err := restored.Summary(testBase.Add(4 * time.Minute))
	if err != nil {
		t.Fatalf("restored summary: %v", err)
	}
	if summary.Events != 2 || summary.Pending != 1 || summary.DeadLetters != 0 {
		t.Fatalf("restored summary = %+v", summary)
	}
	deliveries, err = restored.Deliver("worker-a", 10, testBase.Add(5*time.Minute))
	if err != nil || len(deliveries) != 1 || deliveries[0].EventID != "bak-2" {
		t.Fatalf("restored deliver = %+v, %v", deliveries, err)
	}
	if err := restored.Ack("worker-a", deliveries[0].EventID, testBase.Add(6*time.Minute)); err != nil {
		t.Fatalf("restored ack: %v", err)
	}
	summary, _ = restored.Summary(testBase.Add(7 * time.Minute))
	if summary.Pending != 0 {
		t.Fatalf("restored pending = %d, want 0", summary.Pending)
	}
	restored.Close()

	// Corruption must fail backup verification, not silently restore.
	original, err := os.ReadFile(filepath.Join(backupDir, "events.jsonl"))
	if err != nil {
		t.Fatalf("read backup events: %v", err)
	}
	corrupt := append(append([]byte{}, original...), []byte("not-json\n")...)
	if err := os.WriteFile(filepath.Join(backupDir, "events.jsonl"), corrupt, 0600); err != nil {
		t.Fatalf("corrupt backup: %v", err)
	}
	if _, err := VerifyBackup(backupDir); !errors.Is(err, ErrIntegrityFailed) {
		t.Fatalf("VerifyBackup after corruption = %v, want ErrIntegrityFailed", err)
	}
}

func TestVerifyDetectsSequenceGap(t *testing.T) {
	s := newPlainStore(t)
	mustPublish(t, s, testEnvelope("gap-1", "node-alpha", 1, `{}`), testBase)
	mustPublish(t, s, testEnvelope("gap-2", "node-alpha", 2, `{}`), testBase.Add(time.Minute))
	mustPublish(t, s, testEnvelope("gap-3", "node-alpha", 3, `{}`), testBase.Add(2*time.Minute))
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Simulate torn/lossy log maintenance: drop the middle event but keep the
	// log parseable. Open succeeds; Verify must fail closed.
	path := filepath.Join(s.dir, "events.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, `"gap-2"`) {
			continue
		}
		kept = append(kept, line)
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0600); err != nil {
		t.Fatalf("rewrite events: %v", err)
	}

	reopened, err := Open(s.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	report := reopened.Verify()
	if report.Status != "failed" {
		t.Fatalf("Verify status = %q, want failed (%v)", report.Status, report.Errors)
	}
	found := false
	for _, errMsg := range report.Errors {
		if strings.Contains(errMsg, "sequence gap") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Verify errors = %v, want sequence gap", report.Errors)
	}
}

func TestPublicProjectionExcludesPrivateClassification(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()
	e := testEnvelope("pub-class-private", "node-alpha", 1, `{}`)
	e.Visibility = VisibilityPublic
	e.Classification = ClassificationPrivate
	mustPublish(t, s, e, testBase)

	published, err := s.ObservePublic(testBase.Add(time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("ObservePublic: %v", err)
	}
	if len(published.Observations) != 0 {
		t.Fatalf("private-classified event leaked into public projection: %+v", published.Observations)
	}
	all, _, err := s.Observe(testBase.Add(time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(all) != 1 || all[0].Visibility != string(VisibilityPublic) || all[0].Classification != string(ClassificationPrivate) {
		t.Fatalf("operator projection lost the private-classified public event: %+v", all)
	}
}

func TestPublishDefaultsMissingVisibilityToPrivate(t *testing.T) {
	s := newTestStore(t)
	scoped, err := s.Subscribe(Subscription{
		ID:           "public-only",
		MaxPending:   16,
		MaxAttempts:  2,
		Topics:       []string{"cortex.objective.submitted"},
		Visibilities: []Visibility{VisibilityPublic},
	}, testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("Subscribe scoped: %v", err)
	}
	if scoped.ID != "public-only" {
		t.Fatalf("scoped subscription = %+v", scoped)
	}

	e := testEnvelope("default-vis", "node-alpha", 1, `{}`)
	e.Visibility = ""
	stored, err := s.Publish(e, testBase.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("Publish with empty visibility: %v", err)
	}
	if stored.Visibility != VisibilityPrivate {
		t.Fatalf("default visibility = %q, want private", stored.Visibility)
	}
	deliveries, err := s.Deliver("public-only", 10, testBase.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("Deliver scoped: %v", err)
	}
	if len(deliveries) != 0 {
		t.Fatalf("private event reached public-only subscriber: %+v", deliveries)
	}
	all, err := s.Deliver("worker-a", 10, testBase.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("Deliver worker-a: %v", err)
	}
	if len(all) != 1 || all[0].EventID != "default-vis" {
		t.Fatalf("unscoped subscriber did not receive defaulted event: %+v", all)
	}
}
