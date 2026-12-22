package nativesched

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func ulpStore(t *testing.T) *monolithic0de.Store {
	t.Helper()
	now := func() time.Time { return time.Date(2027, 1, 4, 16, 0, 0, 0, time.UTC) }
	s, err := monolithic0de.Open(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.InitIssuer(); err != nil {
		t.Fatal(err)
	}
	return s
}

func ulpEnroll(t *testing.T, s *monolithic0de.Store, id string) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := s.EnrollPrincipal(id, "agent", id, base64.StdEncoding.EncodeToString(pub), monolithic0de.HashToken(id+"-token"), "founder:test"); err != nil {
		t.Fatal(err)
	}
}

func TestStandingDelegationUsesULP002(t *testing.T) {
	s := ulpStore(t)
	ulpEnroll(t, s, "agent:alia")
	ulpEnroll(t, s, "agent:other")
	d, _, err := s.GrantDelegation("agent:alia", []string{"aift-os/nativesched/alia.observatory"}, []string{"schedule.run"}, 0, 0, "founder:test", "test")
	if err != nil {
		t.Fatal(err)
	}
	sd := StandingDelegation{Source: s}
	if err := sd.Authorize("agent:alia", "schedule.run", "alia.observatory"); err != nil {
		t.Fatalf("granted run denied: %v", err)
	}
	denied := []struct{ principal, op, resource string }{
		{"agent:alia", "schedule.enable", "alia.observatory"}, // operation not granted
		{"agent:alia", "schedule.run", "aetherion.research"},  // scope not covered
		{"agent:alia", "schedule.run", "alia.observatory2"},   // prefix is not containment
		{"agent:other", "schedule.run", "alia.observatory"},   // another principal
		{"agent:alia", "schedule.run", "../alia.observatory"}, // malformed resource
		{"", "schedule.run", "alia.observatory"},              // no principal
	}
	for _, c := range denied {
		if err := sd.Authorize(c.principal, c.op, c.resource); !errors.Is(err, ErrDenied) {
			t.Fatalf("%+v allowed: %v", c, err)
		}
	}
	if _, err := s.RevokeDelegation(d.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if err := sd.Authorize("agent:alia", "schedule.run", "alia.observatory"); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked delegation still allowed: %v", err)
	}
	if _, _, err := s.GrantDelegation("agent:alia", []string{DefaultDelegationScope}, []string{"schedule.run"}, 0, 0, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if err := sd.Authorize("agent:alia", "schedule.run", "aetherion.research"); err != nil {
		t.Fatalf("broad grant denied: %v", err)
	}
	if _, err := s.RevokePrincipal("agent:alia", "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if err := sd.Authorize("agent:alia", "schedule.run", "aetherion.research"); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked principal still allowed: %v", err)
	}
	if err := (StandingDelegation{}).Authorize("agent:alia", "schedule.run", "x"); !errors.Is(err, ErrDenied) {
		t.Fatal("missing source allowed")
	}
}

// End to end: a manual run requested through the scheduler is admitted only
// while the ULP-002 delegation stands.
func TestSchedulerHonoursULP002Revocation(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	m := baseManifest("job")
	m.Trigger = Trigger{Type: "manual"}
	r.registerEnable(m)
	s := ulpStore(t)
	ulpEnroll(t, s, "agent:runner")
	d, _, err := s.GrantDelegation("agent:runner", []string{"aift-os/nativesched/job"}, []string{"schedule.run"}, 0, 0, "founder:test", "test")
	if err != nil {
		t.Fatal(err)
	}
	r.s.Delegation = StandingDelegation{Source: s}
	if _, err := r.s.RequestRun("job", "agent:runner", "k1"); err != nil {
		t.Fatalf("delegated run refused: %v", err)
	}
	if _, err := s.RevokeDelegation(d.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.RequestRun("job", "agent:runner", "k2"); !errors.Is(err, ErrDenied) {
		t.Fatalf("run after revocation: %v", err)
	}
}
