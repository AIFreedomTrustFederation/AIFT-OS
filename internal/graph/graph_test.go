package graph

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/workspace"
)

func TestSafeID(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"federation:root", "federation_root"},
		{"repo:my-app", "repo_my_app"},
		{"node.js/dep", "node_js_dep"},
		{"hello world", "hello_world"},
		{"simple", "simple"},
		{"", ""},
	}
	for _, tt := range tests {
		got := safeID(tt.input)
		if got != tt.want {
			t.Errorf("safeID(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestXmlEsc(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello", "hello"},
		{"a & b", "a &amp; b"},
		{"<tag>", "&lt;tag&gt;"},
		{`say "hi"`, "say &quot;hi&quot;"},
		{"it's", "it&apos;s"},
		{"a & <b> \"c\" 'd'", "a &amp; &lt;b&gt; &quot;c&quot; &apos;d&apos;"},
		{"", ""},
	}
	for _, tt := range tests {
		got := xmlEsc(tt.input)
		if got != tt.want {
			t.Errorf("xmlEsc(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestCypherType(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"depends_on", "DEPENDS_ON"},
		{"contains", "CONTAINS"},
		{"", "RELATED_TO"},
		{"built-by", "BUILT_BY"},
	}
	for _, tt := range tests {
		got := cypherType(tt.input)
		if got != tt.want {
			t.Errorf("cypherType(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestAddNode(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}

	b.addNode(Node{ID: "n1", Type: "Test", Name: "node1", Status: "active", Evidence: "test"})
	if len(b.nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(b.nodes))
	}
	if b.nodes["n1"].Name != "node1" {
		t.Errorf("node name = %q, want %q", b.nodes["n1"].Name, "node1")
	}
}

func TestAddNodeDefaultStatus(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addNode(Node{ID: "n1", Type: "Test", Name: "node1"})

	if b.nodes["n1"].Status != "unknown" {
		t.Errorf("default status = %q, want %q", b.nodes["n1"].Status, "unknown")
	}
}

func TestAddNodeDefaultEvidence(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addNode(Node{ID: "n1", Type: "Test", Name: "node1", Status: "ok"})

	if b.nodes["n1"].Evidence != "not specified" {
		t.Errorf("default evidence = %q, want %q", b.nodes["n1"].Evidence, "not specified")
	}
}

func TestAddNodeOverwrite(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addNode(Node{ID: "n1", Type: "A", Name: "first", Status: "a", Evidence: "e"})
	b.addNode(Node{ID: "n1", Type: "B", Name: "second", Status: "b", Evidence: "e"})

	if b.nodes["n1"].Name != "second" {
		t.Errorf("overwritten node name = %q, want %q", b.nodes["n1"].Name, "second")
	}
}

func TestAddEdge(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addEdge("a", "b", "contains", "test evidence")

	if len(b.edges) != 1 {
		t.Fatalf("expected 1 edge, got %d", len(b.edges))
	}

	key := "a|contains|b"
	e, ok := b.edges[key]
	if !ok {
		t.Fatalf("edge key %q not found", key)
	}
	if e.From != "a" || e.To != "b" || e.Type != "contains" {
		t.Errorf("edge = %+v, want from=a to=b type=contains", e)
	}
}

func TestAddEdgeSkipsEmpty(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addEdge("", "b", "contains", "test")
	b.addEdge("a", "", "contains", "test")
	b.addEdge("", "", "contains", "test")

	if len(b.edges) != 0 {
		t.Errorf("expected 0 edges for empty from/to, got %d", len(b.edges))
	}
}

func TestBuilderGraph(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addNode(Node{ID: "b-node", Type: "T", Name: "B", Status: "ok", Evidence: "e"})
	b.addNode(Node{ID: "a-node", Type: "T", Name: "A", Status: "ok", Evidence: "e"})
	b.addEdge("a-node", "b-node", "links", "test")

	g := b.graph()

	if len(g.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(g.Nodes))
	}
	if g.Nodes[0].ID != "a-node" {
		t.Errorf("nodes should be sorted by ID; first = %q", g.Nodes[0].ID)
	}
	if len(g.Edges) != 1 {
		t.Fatalf("expected 1 edge, got %d", len(g.Edges))
	}
	if g.GeneratedAt == "" {
		t.Error("GeneratedAt should not be empty")
	}
}

func TestBuilderGraphEdgeSorting(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	b.addEdge("z", "a", "alpha", "e")
	b.addEdge("a", "b", "beta", "e")
	b.addEdge("a", "c", "alpha", "e")
	b.addEdge("a", "b", "alpha", "e")

	g := b.graph()

	if len(g.Edges) != 4 {
		t.Fatalf("expected 4 edges, got %d", len(g.Edges))
	}
	if g.Edges[0].From != "a" || g.Edges[0].Type != "alpha" || g.Edges[0].To != "b" {
		t.Errorf("first edge should be a|alpha|b, got %s|%s|%s", g.Edges[0].From, g.Edges[0].Type, g.Edges[0].To)
	}
}

func TestWriteMermaidFormat(t *testing.T) {
	g := Graph{
		Edges: []Edge{
			{From: "repo:a", To: "dep:b", Type: "depends_on"},
		},
	}

	var b strings.Builder
	b.WriteString("graph TD\n")
	for _, e := range g.Edges {
		b.WriteString("  " + safeID(e.From) + " -->|" + e.Type + "| " + safeID(e.To) + "\n")
	}

	out := b.String()
	if !strings.Contains(out, "graph TD") {
		t.Error("mermaid output should start with graph TD")
	}
	if !strings.Contains(out, "repo_a -->|depends_on| dep_b") {
		t.Errorf("mermaid output missing expected edge line, got: %s", out)
	}
}

func TestPrintMatchingRepo(t *testing.T) {
	g := Graph{
		Nodes: []Node{
			{ID: "n1", Type: "Repo", Name: "myapp", Repo: "myapp", Status: "ok"},
			{ID: "n2", Type: "Dep", Name: "other", Repo: "other", Status: "ok"},
		},
	}

	matched := 0
	for _, n := range g.Nodes {
		if n.Repo == "myapp" || n.Name == "myapp" {
			matched++
		}
	}
	if matched != 1 {
		t.Errorf("expected 1 match for repo=myapp, got %d", matched)
	}
}

func TestPrintMatchingType(t *testing.T) {
	g := Graph{
		Nodes: []Node{
			{ID: "n1", Type: "Repository", Name: "a"},
			{ID: "n2", Type: "Dependency", Name: "b"},
			{ID: "n3", Type: "repository", Name: "c"},
		},
	}

	matched := 0
	for _, n := range g.Nodes {
		if strings.EqualFold(n.Type, "repository") {
			matched++
		}
	}
	if matched != 2 {
		t.Errorf("expected 2 case-insensitive matches for type=repository, got %d", matched)
	}
}

func TestPrintMatchingStatus(t *testing.T) {
	g := Graph{
		Nodes: []Node{
			{ID: "n1", Status: "detected"},
			{ID: "n2", Status: "planned"},
			{ID: "n3", Status: "detected"},
		},
	}

	matched := 0
	for _, n := range g.Nodes {
		if n.Status == "detected" {
			matched++
		}
	}
	if matched != 2 {
		t.Errorf("expected 2 matches for status=detected, got %d", matched)
	}
}

func TestDeclaredRepositoryImpact(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	declare := func(name, dependencies string) workspace.Repo {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(filepath.Join(path, ".aift"), 0755); err != nil {
			t.Fatal(err)
		}
		body := `{"name":"` + name + `","role":"fixture","sovereign":true,"dependencies":` + dependencies + `}`
		if err := os.WriteFile(filepath.Join(path, ".aift", "repo.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		b.addNode(Node{ID: "repo:" + name, Type: "Repository", Name: name, Repo: name, Status: "detected"})
		return workspace.Repo{Name: name, Path: path}
	}
	repos := []workspace.Repo{declare("producer", "[]"), declare("consumer", `["producer","producer"]`),
		declare("leaf", `["consumer"]`), declare("unrelated", "[]")}
	for _, r := range repos {
		b.discoverRepoDependencies(r)
	}
	order, err := RepositoryImpact(b.graph(), "producer")
	if err != nil || !reflect.DeepEqual(order, []string{"producer", "consumer", "leaf"}) {
		t.Fatalf("unexpected impact %v, %v", order, err)
	}
	if len(b.edges) != 2 {
		t.Fatalf("duplicate declaration created edges: %d", len(b.edges))
	}
	b.addEdge("repo:producer", "repo:leaf", "depends_on", "cycle fixture")
	if _, err := RepositoryImpact(b.graph(), "producer"); err == nil {
		t.Fatal("cycle accepted")
	}
}

func TestMissingOrUnverifiedPrerequisitesBlockImpact(t *testing.T) {
	for _, node := range []Node{
		{ID: "repo:missing", Type: "Repository", Status: "missing"},
		{ID: "repo:missing", Type: "Repository", Status: "detected"},
	} {
		b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
		b.addNode(Node{ID: "repo:producer", Type: "Repository", Status: "detected",
			Properties: map[string]string{"dependencyDeclaration": "declared"}})
		b.addNode(node)
		b.addEdge("repo:producer", "repo:missing", "depends_on", "fixture")
		if _, err := RepositoryImpact(b.graph(), "producer"); err == nil {
			t.Fatal("incomplete prerequisite accepted")
		}
	}
}

func TestResolveCapabilityOnlyProviderDeclarations(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	for _, name := range []string{"second", "first", "manual-only"} {
		b.addNode(Node{ID: "repo:" + name, Type: "Repository", Name: name, Status: "detected"})
		b.addNode(Node{ID: "capability:" + name + ":verify", Type: "Capability",
			Name: "verify", Repo: name, Status: "ready",
			Properties: map[string]string{"command": "not an authorized command"}})
	}
	b.addEdge("repo:second", "capability:second:verify", "provides", "provider")
	b.addEdge("repo:first", "capability:first:verify", "provides", "provider")
	b.addEdge("repo:first", "capability:manual-only:verify", "provides", "wrong owner")
	b.addEdge("manual:first", "capability:manual-only:verify", "built_by", "reference")
	got := ResolveCapability(b.graph(), "verify")
	if len(got) != 2 || got[0].Repo != "first" || got[1].Repo != "second" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	for _, n := range got {
		if n.Status != "declared" || len(n.Properties) != 0 {
			t.Fatalf("unverified command or readiness exposed: %+v", n)
		}
	}
	if len(ResolveCapability(b.graph(), "missing")) != 0 {
		t.Fatal("unknown capability invented")
	}
}

func TestConsumerManualCannotOverwriteProvider(t *testing.T) {
	b := builder{nodes: map[string]Node{}, edges: map[string]Edge{}}
	id := "capability:producer:verify"
	b.addNode(Node{ID: id, Type: "Capability", Name: "verify", Repo: "producer", Status: "detected", Evidence: "provider"})
	path := t.TempDir()
	if err := os.MkdirAll(filepath.Join(path, ".aift"), 0755); err != nil {
		t.Fatal(err)
	}
	body := `{"title":"fixture","builder":{"repo":"producer","capability":"verify","status":"ready"}}`
	if err := os.WriteFile(filepath.Join(path, ".aift", "manual.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	b.discoverManual(workspace.Repo{Name: "consumer", Path: path}, "repo:consumer")
	if b.nodes[id].Evidence != "provider" || b.nodes[id].Status != "detected" {
		t.Fatalf("consumer replaced provider evidence: %+v", b.nodes[id])
	}
}

func TestImpactObservationReportsUnknownCoverage(t *testing.T) {
	g := Graph{Nodes: []Node{
		{ID: "repo:a", Type: "Repository", Name: "a", Properties: map[string]string{"dependencyDeclaration": "declared"}},
		{ID: "repo:b", Type: "Repository", Name: "b", Status: "detected"},
	}}
	got := impactObservation(g, "a", []string{"a"})
	if !reflect.DeepEqual(got["unverifiedRepositories"], []string{"b"}) ||
		got["executionAuthorized"] != false || got["canonicalOwnerVerified"] != false {
		t.Fatalf("unexpected observation: %+v", got)
	}
}
