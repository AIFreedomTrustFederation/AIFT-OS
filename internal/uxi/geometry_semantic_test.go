package uxi

import "testing"

func TestRepositorySemanticMotif(t *testing.T) {
	tests := []struct{ id, role, want string }{
		{"aift-os", "federation-kernel", "flower-of-life"},
		{"booksmith-ai", "knowledge-application", "temporal-growth-rings"},
		{"aether-coin-biozonecurrency", "stewardship-application", "golden-angle-phyllotaxis"},
		{"aift-os", "federated-application", ""},
		{"unknown", "federation-kernel", ""},
		{"", "", ""},
	}
	for _, tt := range tests {
		if got := repositorySemanticMotif(tt.id, tt.role); got != tt.want {
			t.Errorf("motif(%q,%q) = %q; want %q", tt.id, tt.role, got, tt.want)
		}
	}
}

func TestSemanticMotifPreservesRoleGeometry(t *testing.T) {
	repo := Repository{ID: "aift-os", Name: "AIFT-OS", Role: "federation-kernel"}
	world := BuildFederationGeometry([]Repository{repo})
	if len(world.Nodes) != 1 {
		t.Fatalf("expected one node, got %d", len(world.Nodes))
	}
	node := world.Nodes[0]
	if node.SemanticMotif != "flower-of-life" || node.SacredForm != sacredForm(repo.Role) || node.Symmetry != sacredSymmetry(repo.Role) {
		t.Fatalf("unexpected geometry: %+v", node)
	}
	if world.Schema != geometrySchemaV1 {
		t.Fatalf("schema changed: %s", world.Schema)
	}
}

func TestModuleSemanticGeometry(t *testing.T) {
	nodes := capabilityGeometry([]Capability{
		{Name: "Authorization", ModuleID: "monolithic0de", Status: "detected"},
		{Name: "Monolithic0de", Status: "detected"},
		{Name: "Unknown", ModuleID: "unknown", Status: "blocked"},
	})
	if len(nodes) != 3 {
		t.Fatalf("expected three capabilities, got %d", len(nodes))
	}
	if nodes[0].ModuleID != "monolithic0de" || nodes[0].SemanticMotif != "nested-authorization-gates" || nodes[0].Status != "detected" {
		t.Fatalf("unexpected explicit module geometry: %+v", nodes[0])
	}
	if nodes[1].SemanticMotif != "" || nodes[2].SemanticMotif != "" || nodes[2].Status != "blocked" {
		t.Fatal("unknown or display-only identities must not acquire semantic motifs or change status")
	}
}
