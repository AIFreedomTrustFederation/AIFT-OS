package federation

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/config"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/workflow"
)

// TestWritesIntegrationArtifacts exercises the real Scan path used by the
// federation smoke test. It writes only when AIFT_FEDERATION_ARTIFACT_TEST=1 so
// normal unit tests cannot modify the checkout.
func TestWritesIntegrationArtifacts(t *testing.T) {
	if os.Getenv("AIFT_FEDERATION_ARTIFACT_TEST") != "1" {
		t.Skip("integration artifact generation requires AIFT_FEDERATION_ARTIFACT_TEST=1")
	}
	cfg := config.Load()
	if cfg.OSHome == "" {
		t.Fatal("AIFT_OS_HOME is required for integration artifact generation")
	}
	if err := os.MkdirAll(filepath.Join(cfg.OSHome, "registry"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := workflow.WriteRegistry(cfg); err != nil {
		t.Fatalf("write workflows: %v", err)
	}
	if err := Scan(cfg); err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, name := range []string{"registry/federation-snapshot.json", "registry/workflows.json"} {
		if _, err := os.Stat(filepath.Join(cfg.OSHome, name)); err != nil {
			t.Fatalf("missing integration artifact %s: %v", name, err)
		}
	}
}
