package nervous

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTopicScopeValidationAndMatching(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()

	if _, err := s.Subscribe(Subscription{ID: "bad-topic", MaxPending: 2, MaxAttempts: 2, Topics: []string{"Bad Topic"}}, testBase); !errors.Is(err, ErrInvalidTopicPattern) {
		t.Fatalf("invalid topic pattern = %v, want ErrInvalidTopicPattern", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "bad-visibility", MaxPending: 2, MaxAttempts: 2, Visibilities: []Visibility{"secret"}}, testBase); !errors.Is(err, ErrInvalidVisibility) {
		t.Fatalf("invalid visibility = %v, want ErrInvalidVisibility", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "mixed", MaxPending: 2, MaxAttempts: 2, Topics: []string{"events.*", "exact"}, Visibilities: []Visibility{VisibilityPublic, VisibilityPrivate}}, testBase); err != nil {
		t.Fatalf("mixed scopes rejected: %v", err)
	}

	if !topicMatches("events.*", "events.public.one") {
		t.Fatalf("wildcard did not match prefixed topic")
	}
	if topicMatches("events.public.*", "events.public") {
		t.Fatalf("wildcard matched a topic without the expected segment")
	}
	if !topicMatches("exact", "exact") {
		t.Fatalf("exact pattern did not match")
	}
	if topicMatches("events.*", "other.event") {
		t.Fatalf("wildcard matched an unrelated prefix")
	}
}

func TestAttestationValidationPaths(t *testing.T) {
	s, verifierKey := newVerifierStore(t)
	defer s.Close()

	e := testEnvelope("att-2", "node-alpha", 1, `{}`)
	e.Visibility = VisibilityPublic
	stored := mustPublish(t, s, e, testBase)
	digest := eventContentDigest(&e)

	if _, err := s.RecordAttestation(AttestationInput{ID: "att-x", EventID: "missing", VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: digest}, testBase); !errors.Is(err, ErrUnknownEvent) {
		t.Fatalf("unknown event = %v, want ErrUnknownEvent", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-x", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: "rsa", EventDigest: digest}, testBase); !errors.Is(err, ErrAttestationInvalid) {
		t.Fatalf("bad method = %v, want ErrAttestationInvalid", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-x", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: "xyz"}, testBase); !errors.Is(err, ErrAttestationInvalid) {
		t.Fatalf("bad digest = %v, want ErrAttestationInvalid", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-dup", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: digest}, testBase); err != nil {
		t.Fatalf("first attestation: %v", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-dup", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: digest}, testBase); !errors.Is(err, ErrAttestationExists) {
		t.Fatalf("duplicate id = %v, want ErrAttestationExists", err)
	}
	// Same verifier/event with the same digest is idempotent.
	again, err := s.RecordAttestation(AttestationInput{ID: "att-other", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: digest}, testBase)
	if err != nil || again.ID != "att-dup" {
		t.Fatalf("idempotent attestation = %+v, %v", again, err)
	}
	// Same verifier/event with a different digest is contradictory.
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-conflict", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: verifierKey, Method: attestationMethodDigest, EventDigest: strings.Repeat("f", 64)}, testBase); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("conflicting attestation = %v, want ErrDigestMismatch", err)
	}

	// A verifier node without the verification capability is ineligible.
	if err := s.RegisterNode(Node{ID: "verifier-b", KeyID: testKeyID(7), Capabilities: []Capability{{Name: "compute", Version: "1.0.0"}}}, testBase.Add(time.Minute)); err != nil {
		t.Fatalf("register verifier-b: %v", err)
	}
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-b", EventID: stored.ID, VerifierNode: "verifier-b", VerifierKeyID: testKeyID(7), Method: attestationMethodDigest, EventDigest: digest}, testBase); !errors.Is(err, ErrVerifierInvalid) {
		t.Fatalf("ineligible verifier = %v, want ErrVerifierInvalid", err)
	}
	// A key id that does not match the enrolled node is rejected.
	if _, err := s.RecordAttestation(AttestationInput{ID: "att-key", EventID: stored.ID, VerifierNode: "verifier-a", VerifierKeyID: testKeyID(8), Method: attestationMethodDigest, EventDigest: digest}, testBase); !errors.Is(err, ErrVerifierInvalid) {
		t.Fatalf("wrong key = %v, want ErrVerifierInvalid", err)
	}
}

func TestBackupRestoreRejectsNonEmptyDestinations(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()
	mustPublish(t, s, testEnvelope("bk-1", "node-alpha", 1, `{}`), testBase)

	dest := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(s, dest); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if _, err := Backup(s, dest); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("second Backup = %v, want ErrBackupExists", err)
	}
	nonEmpty := filepath.Join(t.TempDir(), "non-empty")
	if err := os.MkdirAll(nonEmpty, 0755); err != nil {
		t.Fatalf("mkdir non-empty: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nonEmpty, "keep"), []byte("x"), 0600); err != nil {
		t.Fatalf("seed non-empty: %v", err)
	}
	if _, err := RestoreBackup(dest, nonEmpty); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("RestoreBackup into non-empty = %v, want ErrBackupExists", err)
	}
	if _, err := VerifyBackup(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, ErrIntegrityFailed) {
		t.Fatalf("VerifyBackup missing = %v, want ErrIntegrityFailed", err)
	}
}

func TestVerifyDetectsUnknownDelivery(t *testing.T) {
	s := newPlainStore(t)
	mustPublish(t, s, testEnvelope("ref-1", "node-alpha", 1, `{}`), testBase)
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Append a transition referencing an unknown subscriber. Open still parses
	// it; Verify must fail closed instead of trusting it.
	f, err := os.OpenFile(filepath.Join(s.dir, "deliveries.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatalf("open deliveries: %v", err)
	}
	_, err = f.WriteString(`{"subscriber":"ghost","event_id":"ref-1","state":"pending","attempts":0,"updated_at":"2026-12-14T12:00:00Z"}` + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("append delivery: %v %v", err, closeErr)
	}

	reopened, err := Open(s.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	report := reopened.Verify()
	if report.Status != "failed" {
		t.Fatalf("Verify = %q, want failed", report.Status)
	}
	found := false
	for _, errMsg := range report.Errors {
		if strings.Contains(errMsg, "unknown subscriber") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Verify errors = %v, want unknown subscriber", report.Errors)
	}
}

func TestPublicProjectionEmpty(t *testing.T) {
	s := newPlainStore(t)
	defer s.Close()
	set, err := s.ObservePublic(testBase.Add(time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("ObservePublic: %v", err)
	}
	if set.Summary.Events != 0 || len(set.Observations) != 0 {
		t.Fatalf("public projection = %+v", set.Summary)
	}
}
