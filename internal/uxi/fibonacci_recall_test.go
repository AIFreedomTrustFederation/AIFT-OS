package uxi

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestFibonacciRecallDurableSession(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "store")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.CreateSession("recall")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		s, err = store.AppendExchange(s.ID,
			Turn{Role: "user", Content: fmt.Sprintf("message %d", i)},
			Turn{Role: "assistant", Content: fmt.Sprintf("answer %d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	first, last := s.Turns[0].ID, s.Turns[99].ID
	other, err := store.CreateSession("private unrelated")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendTurn(other.ID, Turn{Role: "user", Content: "message confidential_other_session"}); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(store, root, fakeCompleter{text: "NOT USED"})
	if err != nil {
		t.Fatal(err)
	}
	s, err = engine.HandleMessage(context.Background(), s.ID, "/recall message 0")
	if err != nil {
		t.Fatal(err)
	}
	a := s.Turns[len(s.Turns)-1]
	if !strings.Contains(a.Content, first) || strings.Contains(a.Content, "confidential_other_session") ||
		strings.Contains(a.Content, "NOT USED") || a.Metadata["mode"] != "deterministic-memory-recall" {
		t.Fatalf("unexpected recall: %s", a.Content)
	}
	s, err = engine.HandleMessage(context.Background(), s.ID, "/recall answer 49")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Turns[len(s.Turns)-1].Content, last) || len(s.Turns) != 104 ||
		s.Turns[0].ID != first || s.Turns[99].ID != last {
		t.Fatal("original history not preserved or latest source missing")
	}
}

func TestRecallBoundsAndFibonacciBands(t *testing.T) {
	for age, want := range map[int]int{1: 1, 2: 2, 3: 3, 4: 5, 5: 5, 6: 8, 100: 144} {
		if got := fibonacciAgeBand(age); got != want {
			t.Fatalf("age %d: band %d want %d", age, got, want)
		}
	}
	turns := make([]Turn, recallMaxTurns+1)
	for i := range turns {
		turns[i] = Turn{ID: fmt.Sprintf("turn_%d", i), Role: "user", Content: "alpha " + strings.Repeat("界", 400)}
	}
	r := recallSession(turns, "alpha")
	if r.scanned != recallMaxTurns || r.omitted != 1 || len(r.hits) != recallMaxHits ||
		len([]rune(r.hits[0].excerpt)) > recallExcerptRunes+2 {
		t.Fatalf("unbounded recall: %#v", r)
	}
	if !recallSession(turns, strings.Repeat("x", 129)).invalidQuery {
		t.Fatal("oversize query accepted")
	}
	if len(recallSession(turns, "absent").hits) != 0 {
		t.Fatal("invented a recall hit")
	}
}
