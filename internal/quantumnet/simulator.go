// Package quantumnet contains a bounded ideal statevector reference model.
// It does not contact quantum hardware, mutate a network, or issue authority.
package quantumnet

import (
	"math"
	"math/cmplx"
)

const EvidenceClass = "SIMULATION_ONLY"

// Four qubits: A (endpoint), B and C (relay), D (endpoint).
type state [16]complex128

func single(s *state, q int, m [2][2]complex128) {
	mask := 1 << q
	for i := 0; i < len(s); i++ {
		if i&mask != 0 {
			continue
		}
		j := i | mask
		a, b := s[i], s[j]
		s[i] = m[0][0]*a + m[0][1]*b
		s[j] = m[1][0]*a + m[1][1]*b
	}
}

func hadamard(s *state, q int) {
	h := complex(math.Sqrt(0.5), 0)
	single(s, q, [2][2]complex128{{h, h}, {h, -h}})
}
func x(s *state, q int) { single(s, q, [2][2]complex128{{0, 1}, {1, 0}}) }
func z(s *state, q int) { single(s, q, [2][2]complex128{{1, 0}, {0, -1}}) }

func cnot(s *state, control, target int) {
	c, t := 1<<control, 1<<target
	for i := 0; i < len(s); i++ {
		if i&c != 0 && i&t == 0 {
			j := i | t
			s[i], s[j] = s[j], s[i]
		}
	}
}

// project returns the conditional post-measurement state and Born probability.
// Enumerating all outcomes avoids a random sampling claim.
func project(s state, q, bit int) (state, float64) {
	mask := 1 << q
	p := 0.0
	for i, a := range s {
		if (i&mask)>>q != bit {
			s[i] = 0
		} else {
			p += math.Pow(cmplx.Abs(a), 2)
		}
	}
	if p > 0 {
		scale := complex(math.Sqrt(p), 0)
		for i := range s {
			s[i] /= scale
		}
	}
	return s, p
}

func bellFidelity(s state, a, b int) float64 {
	mask := (1 << a) | (1 << b)
	f := 0.0
	for i := range s {
		if i&mask == 0 {
			f += math.Pow(cmplx.Abs((s[i]+s[i|mask])*complex(math.Sqrt(0.5), 0)), 2)
		}
	}
	// Only remove floating-point overshoot at the ideal probability boundary.
	if f > 1 && f < 1+1e-12 {
		return 1
	}
	return f
}

// Ideal CHSH expectation for the explicitly fixed settings
// A0=Z,A1=X,B0=(Z+X)/sqrt(2),B1=(Z-X)/sqrt(2). Not a measured Bell witness.
func chsh(s state, a, b int) float64 {
	mask := (1 << a) | (1 << b)
	zz, xx := 0.0, 0.0
	for i, amp := range s {
		parity := ((i >> a) ^ (i >> b)) & 1
		sign := 1.0
		if parity == 1 {
			sign = -1
		}
		zz += sign * math.Pow(cmplx.Abs(amp), 2)
		xx += real(cmplx.Conj(amp) * s[i^mask])
	}
	return math.Sqrt2 * (zz + xx)
}

type Outcome struct {
	RelayBits                [2]int  `json:"relay_bits"`
	Probability              float64 `json:"probability"`
	UncorrectedBellFidelity  float64 `json:"uncorrected_bell_fidelity"`
	CorrectedBellFidelity    float64 `json:"corrected_bell_fidelity"`
	CorrectedCHSHExpectation float64 `json:"corrected_chsh_expectation"`
	ClassicalCorrectionBits  int     `json:"classical_correction_bits"`
}

type Report struct {
	Schema                    string    `json:"schema"`
	EvidenceClass             string    `json:"evidence_class"`
	Protocol                  string    `json:"protocol"`
	PhysicalEntanglement      bool      `json:"physical_entanglement_established"`
	HardwareNodes             int       `json:"verified_hardware_nodes"`
	ProductionReady           bool      `json:"production_ready"`
	IssuanceEligible          bool      `json:"issuance_eligible"`
	InitialLinkABFidelity     float64   `json:"initial_link_ab_fidelity"`
	InitialLinkCDFidelity     float64   `json:"initial_link_cd_fidelity"`
	InitialEndpointADFidelity float64   `json:"initial_endpoint_ad_fidelity"`
	Outcomes                  []Outcome `json:"outcomes"`
}

// SimulateSwap prepares Phi+ pairs AB and CD, performs the relay Bell
// measurement on B,C, and applies the two classical Pauli correction bits to D.
// It enumerates all four conditional states; nothing is sent to real devices.
func SimulateSwap() Report {
	var s state
	s[0] = 1
	hadamard(&s, 0)
	cnot(&s, 0, 1)
	hadamard(&s, 2)
	cnot(&s, 2, 3)
	r := Report{
		Schema: "aift.quantumnet.simulation.v1", EvidenceClass: EvidenceClass,
		Protocol:                  "ideal-four-qubit-entanglement-swapping",
		InitialLinkABFidelity:     bellFidelity(s, 0, 1),
		InitialLinkCDFidelity:     bellFidelity(s, 2, 3),
		InitialEndpointADFidelity: bellFidelity(s, 0, 3),
	}
	cnot(&s, 1, 2)
	hadamard(&s, 1)
	for b := 0; b < 2; b++ {
		bs, bp := project(s, 1, b)
		for c := 0; c < 2; c++ {
			cs, cp := project(bs, 2, c)
			o := Outcome{RelayBits: [2]int{b, c}, Probability: bp * cp,
				UncorrectedBellFidelity: bellFidelity(cs, 0, 3),
				ClassicalCorrectionBits: 2}
			if c == 1 {
				x(&cs, 3)
			}
			if b == 1 {
				z(&cs, 3)
			}
			o.CorrectedBellFidelity = bellFidelity(cs, 0, 3)
			o.CorrectedCHSHExpectation = chsh(cs, 0, 3)
			r.Outcomes = append(r.Outcomes, o)
		}
	}
	return r
}
