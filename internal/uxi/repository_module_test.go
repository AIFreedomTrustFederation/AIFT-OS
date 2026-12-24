package uxi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeModuleManifestDiscovery(t *testing.T) {
	root := filepath.Join(t.TempDir(), "AIFT-OS")
	dir := filepath.Join(root, "manifests")
	if err := os.MkdirAll(dir, 0755); err != nil { t.Fatal(err) }
	for name, data := range map[string]string{
		"monolithic0de.module.json": `{"id":"monolithic0de","repo":"AIFT-OS","name":"Monolithic0de","kind":"native-module","status":"active"}`,
		"wrong.module.json": `{"id":"wrong","repo":"Other","name":"Wrong","kind":"native-module"}`,
		"alias.module.json": `{"id":"monolithic0de","repo":"AIFT-OS","name":"Alias","kind":"native-module"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir,name), []byte(data), 0600); err != nil { t.Fatal(err) }
	}
	got := appendNativeModuleCapabilities(root,nil)
	if len(got) != 1 || got[0].ModuleID != "monolithic0de" || got[0].Status != "detected" {
		t.Fatalf("unexpected discovered capabilities: %+v",got)
	}
	if len(appendNativeModuleCapabilities(root,got)) != 1 { t.Fatal("duplicate module") }
	nodes := capabilityGeometry(got)
	if nodes[0].SemanticMotif != "nested-authorization-gates" { t.Fatal("missing module geometry") }
}
