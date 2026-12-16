package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeSchedulerCLIValidatesRegisteredRoles(t *testing.T) {
	roles := filepath.Join("..", "..", nativeSchedulerRolesPath)
	if err := runNativeScheduler([]string{"validate", "--file", roles}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := runNativeScheduler([]string{"roles", "--file", roles}); err != nil {
		t.Fatalf("roles: %v", err)
	}
}

func TestNativeSchedulerCLIRejectsUnsafeManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	// leaseSecondsMax above the 600 second ULP-001 maximum must be rejected.
	bad := `{"id":"x.y","label":"x","schema":"aift.schedule.v1","revision":1,"enabled":false,"ownerModule":"aift-os","scope":"node","risk":"read_only","handler":"x.y","trigger":{"type":"manual"},"capabilities":["read"],"dependsOn":[],"execution":{"provider":"native","timeoutSeconds":60,"leaseSecondsMax":601,"maxConcurrent":1,"resources":{"cpuMillis":100,"memoryMiB":64,"diskMiB":16,"outputKiB":64,"networkPolicy":"deny_by_default"}},"recovery":{"missedRuns":"skip","maxCatchUp":0,"maxAttempts":1},"receiptRequired":true,"acceptanceIds":["A01"]}`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runNativeScheduler([]string{"validate", "--file", path})
	if err == nil || !strings.Contains(err.Error(), "lease") {
		t.Fatalf("expected lease bound rejection, got %v", err)
	}
}

func TestNativeSchedulerCLIStatusDoesNotCreateStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	if err := runNativeScheduler([]string{"status", "--dir", dir}); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("status created %s", dir)
	}
}
