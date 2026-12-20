package modulectl

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func TestULPAuthorizerBindsLeaseHolderScopeRevisionOperation(t *testing.T) {
	store, err := monolithic0de.Open(filepath.Join(t.TempDir(), "leases"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lease, _, err := store.Acquire(monolithic0de.AcquireRequest{
		Holder: "hermes", Scope: "module/svc/start", Revision: "sha256:old", TTL: 600 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	auth := &ULPAuthorizer{Store: store, Holder: "hermes", Scope: lease.Scope, LeaseID: lease.ID, Fencing: lease.Fencing, Revision: lease.Revision, Operations: []string{"start"}}
	if err := auth.Authorize(Mutation{ModuleID: "svc", Operation: "start", Revision: lease.Revision}); err != nil {
		t.Fatalf("authorized lease denied: %v", err)
	}
	if err := auth.Authorize(Mutation{ModuleID: "svc", Operation: "stop", Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("operation not bound: %v", err)
	}
	if err := auth.Authorize(Mutation{ModuleID: "svc", Operation: "start", Revision: "sha256:new"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revision not bound: %v", err)
	}
	if err := auth.Authorize(Mutation{ModuleID: "other", Operation: "start", Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("cross-module lease accepted: %v", err)
	}
	broadened := *auth
	broadened.Operations = []string{"start", "stop", "remove-data"}
	for _, op := range []string{"stop", "remove-data"} {
		if err := broadened.Authorize(Mutation{ModuleID: "svc", Operation: op, Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("caller-expanded grant accepted %s: %v", op, err)
		}
	}
	empty := *auth
	empty.Operations = nil
	if err := empty.Authorize(Mutation{ModuleID: "svc", Operation: "start", Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty operation grant accepted: %v", err)
	}
	bad := *auth
	bad.Fencing = lease.Fencing + 1
	if err := bad.Authorize(Mutation{ModuleID: "svc", Operation: "start", Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("fencing not bound: %v", err)
	}
	badHolder := *auth
	badHolder.Holder = "other"
	if err := badHolder.Authorize(Mutation{ModuleID: "svc", Operation: "start", Revision: lease.Revision}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("holder not bound: %v", err)
	}
}
