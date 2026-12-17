package monolithic0de

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestRealProcessTerminationRecovery kills a real test-process helper at three
// durable boundaries of an external-conditional transaction: after the prepared
// intent, after the external conditional write but before the state commit, and
// after the state/receipt commit. The parent reopens the store, reconciles, and
// verifies the resource and receipt against the actual outcome. This is a real
// process termination, not an in-process simulated error.
func TestRealProcessTerminationRecovery(t *testing.T) {
	if os.Getenv("AIFT_CRASH_HELPER") == "1" {
		t.Skip("crash helper process")
	}
	bin := buildCrashHelper(t)
	cases := []struct {
		point     string
		wantState string
		wantRev   int64
	}{
		{point: "after_prepare", wantState: "aborted", wantRev: 0},
		{point: "after_resource_write", wantState: "committed", wantRev: 1},
		{point: "after_commit", wantState: "committed", wantRev: 1},
	}
	for _, tc := range cases {
		t.Run(tc.point, func(t *testing.T) {
			dir := t.TempDir()
			resPath := filepath.Join(dir, "resource.json")
			key := "crash-" + tc.point
			cmd := exec.Command(bin, "-test.run=TestCrashHelper", "--")
			cmd.Env = append(os.Environ(),
				"AIFT_CRASH_HELPER=1",
				"AIFT_CRASH_DIR="+dir,
				"AIFT_CRASH_RESOURCE="+resPath,
				"AIFT_CRASH_KEY="+key,
				"AIFT_CRASH_POINT="+tc.point,
			)
			err := cmd.Run()
			if err == nil {
				t.Fatalf("helper did not terminate at %s", tc.point)
			}
			if ws, ok := err.(*exec.ExitError); ok {
				if status, ok := ws.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
					t.Fatalf("helper exited abnormally at %s: %v", tc.point, err)
				}
			}
			s, err := Open(dir, time.Now)
			if err != nil {
				t.Fatalf("reopen after %s: %v", tc.point, err)
			}
			tx, err := s.ReconcileTransaction(key)
			if err != nil {
				t.Fatalf("reconcile after %s: %v", tc.point, err)
			}
			if tx.State != tc.wantState {
				t.Fatalf("transaction state = %s, want %s (detail=%q)", tx.State, tc.wantState, tx.Detail)
			}
			res, err := s.GetResource("ext")
			if err != nil {
				t.Fatalf("get resource: %v", err)
			}
			if res.Revision != tc.wantRev {
				t.Fatalf("resource revision = %d, want %d", res.Revision, tc.wantRev)
			}
			if tc.wantState == "committed" {
				if tx.Receipt == nil {
					t.Fatal("committed transaction has no receipt")
				}
				if tx.Receipt.ResourceRevision != 1 {
					t.Fatalf("receipt revision = %d, want 1", tx.Receipt.ResourceRevision)
				}
				_, pub, err := s.IssuerPublicKey()
				if err != nil {
					t.Fatalf("issuer public key: %v", err)
				}
				if err := VerifyReceipt(*tx.Receipt, pub); err != nil {
					t.Fatalf("verify receipt: %v", err)
				}
			} else if tx.Receipt != nil {
				t.Fatal("aborted transaction must not carry a receipt")
			}
		})
	}
}

func buildCrashHelper(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain unavailable for crash helper: %v", err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "crash.test")
	cmd := exec.Command(goBin, "test", "-tags", "aift_crash_test", "-c", "-o", bin, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build crash helper: %v\n%s", err, out)
	}
	return bin
}

func TestCrashHelper(t *testing.T) {
	if os.Getenv("AIFT_CRASH_HELPER") != "1" {
		t.Skip("parent-only helper")
	}
	dir := os.Getenv("AIFT_CRASH_DIR")
	resPath := os.Getenv("AIFT_CRASH_RESOURCE")
	key := os.Getenv("AIFT_CRASH_KEY")
	if err := os.WriteFile(resPath, []byte(`{"revision":0,"value":"0"}`), 0600); err != nil {
		t.Fatalf("write resource: %v", err)
	}
	s, l := crashSetup(t, dir, resPath)
	req := txReq(l, key, "ext", 0, `"v1"`)
	req.Driver = "external-conditional"
	if _, err := s.ExecuteTransaction("agent:tx", req); err != nil {
		t.Fatalf("helper execute: %v", err)
	}
	t.Fatalf("helper reached the end without a crash point")
}

func crashSetup(t *testing.T, dir, resPath string) (*Store, *Lease) {
	t.Helper()
	s, err := Open(dir, time.Now)
	if err != nil {
		t.Fatalf("open crash store: %v", err)
	}
	if _, _, err := s.InitIssuer(); err != nil {
		t.Fatalf("init issuer: %v", err)
	}
	enroll(t, s, "agent:tx", "write")
	l, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
		Scope:      hfsScope,
		Revision:   "r1",
		Operations: []string{"write"},
		Executing:  true,
	})
	if err != nil {
		t.Fatalf("acquire helper lease: %v", err)
	}
	if err := s.mutate(func(st *State) error {
		st.Resources["ext"] = &Resource{ID: "ext", Driver: "external-conditional", Revision: 0, Path: resPath}
		return nil
	}); err != nil {
		t.Fatalf("add external resource: %v", err)
	}
	return s, l
}
