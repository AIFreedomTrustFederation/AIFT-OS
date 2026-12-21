package quantumnet

import (
	"math"
	"testing"
)

func closeTo(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestEntanglementSwapAllFourOutcomes(t *testing.T) {
	r := SimulateSwap()
	if !closeTo(r.InitialLinkABFidelity, 1) || !closeTo(r.InitialLinkCDFidelity, 1) || !closeTo(r.InitialEndpointADFidelity, 0.25) {
		t.Fatalf("incorrect initial states: %+v", r)
	}
	if len(r.Outcomes) != 4 {
		t.Fatal("expected four outcomes")
	}
	total := 0.0
	seen := map[[2]int]bool{}
	for _, o := range r.Outcomes {
		if seen[o.RelayBits] {
			t.Fatal("duplicate outcome")
		}
		seen[o.RelayBits] = true
		if !closeTo(o.Probability, 0.25) || !closeTo(o.CorrectedBellFidelity, 1) || !closeTo(o.CorrectedCHSHExpectation, 2*math.Sqrt2) || o.ClassicalCorrectionBits != 2 {
			t.Fatalf("incorrect branch: %+v", o)
		}
		if o.RelayBits == [2]int{0, 0} {
			if !closeTo(o.UncorrectedBellFidelity, 1) {
				t.Fatal("zero correction state")
			}
		} else if !closeTo(o.UncorrectedBellFidelity, 0) {
			t.Fatal("missing correction not detected")
		}
		total += o.Probability
	}
	if !closeTo(total, 1) {
		t.Fatalf("probabilities total %v", total)
	}
}

// A separable state is not an ideal Bell pair and cannot yield the modeled
// entanglement witness. This is an additional simulation negative control.
func TestSeparableNegativeControl(t *testing.T) {
	var s state
	s[0] = 1
	if !closeTo(bellFidelity(s, 0, 3), 0.5) || chsh(s, 0, 3) > 2 {
		t.Fatal("separable state mislabeled")
	}
}
func TestSimulationNeverClaimsHardwareOrIssuance(t *testing.T) {
	r := SimulateSwap()
	if r.EvidenceClass != "SIMULATION_ONLY" || r.PhysicalEntanglement || r.HardwareNodes != 0 || r.ProductionReady || r.IssuanceEligible {
		t.Fatal("invalid simulation assurance")
	}
}
