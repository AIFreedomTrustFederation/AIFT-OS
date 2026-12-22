package nativesched

import (
	"fmt"
	"regexp"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

// DefaultDelegationScope is the ULP-002 scope prefix under which scheduler
// resources are named. A standing delegation for "aift-os/nativesched" covers
// every schedule, occurrence and handler target; a narrower grant such as
// "aift-os/nativesched/alia.observatory" covers one.
const DefaultDelegationScope = "aift-os/nativesched"

// DelegationSource is the read side of ULP-002 standing delegation, satisfied
// by *monolithic0de.Store.
type DelegationSource interface {
	Delegations(principal string) ([]monolithic0de.Delegation, error)
}

// StandingDelegation binds the scheduler's Delegation check to ULP-002
// (internal/monolithic0de). It allows an operation only when the principal
// holds an active delegation whose operations include it and one of whose
// scopes covers the resource. Revoking the delegation or the principal in
// Monolithic0de denies the next check. It is necessary, never sufficient:
// the lease is still checked at every protected mutation boundary.
type StandingDelegation struct {
	Source DelegationSource
	// Scope is the resource prefix; empty means DefaultDelegationScope.
	Scope string
}

var delegationSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:@._+-]{0,127}$`)

func (d StandingDelegation) Authorize(principal, operation, resource string) error {
	if d.Source == nil {
		return fmt.Errorf("%w: no ULP-002 delegation source configured", ErrDenied)
	}
	if principal == "" || operation == "" || !delegationSegment.MatchString(resource) {
		return fmt.Errorf("%w: delegation request is not well formed", ErrDenied)
	}
	prefix := d.Scope
	if prefix == "" {
		prefix = DefaultDelegationScope
	}
	scope := prefix + "/" + resource
	grants, err := d.Source.Delegations(principal)
	if err != nil {
		return fmt.Errorf("%w: delegation lookup failed: %v", ErrDenied, err)
	}
	for _, g := range grants {
		if g.Status != "active" || g.Principal != principal || !containsString(g.Operations, operation) {
			continue
		}
		for _, p := range g.Scopes {
			if p == scope || (len(scope) > len(p) && scope[:len(p)] == p && scope[len(p)] == '/') {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: no active ULP-002 delegation for %s to %s on %s", ErrDenied, principal, operation, scope)
}

func containsString(items []string, want string) bool {
	for _, s := range items {
		if s == want {
			return true
		}
	}
	return false
}
