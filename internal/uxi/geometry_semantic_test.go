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
