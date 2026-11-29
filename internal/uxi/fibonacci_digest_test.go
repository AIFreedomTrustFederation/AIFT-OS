package uxi

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func digestSession(n int) []Turn {
	turns := make([]Turn, 0, n)
	for i := 0; i < n; i++ {
		role, content := "user", fmt.Sprintf("We discussed garden plot %d and its irrigation schedule. More detail follows here.", i)
		if i%2 == 1 {
			role, content = "assistant", fmt.Sprintf("GENERATED reply %d with an invented claim.", i)
		}
		turns = append(turns, Turn{ID: fmt.Sprintf("t%03d", i), Role: role, Content: content})
	}
	return turns
}

func TestFibonacciBlocksGrowWithAge(t *testing.T) {
	got := fibonacciBlocks(80)
	want := []int{8, 13, 21, 34, 4}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("blocks %v, want %v", got, want)
	}
	if len(fibonacciBlocks(0)) != 0 {
		t.Fatal("no blocks for no turns")
	}
}

func TestDigestsQuoteOnlyTheUsersOwnWordsExactly(t *testing.T) {
	turns := digestSession(80)
	ds := BuildDigests(turns)
	if len(ds) != 5 || ds[0].LastTurnID != "t079" || ds[0].BlockSize != 8 {
		t.Fatalf("expected 5 newest-first blocks, got %d (first %+v)", len(ds), ds[0])
	}
	byID := map[string]Turn{}
	for _, tr := range turns {
		byID[tr.ID] = tr
	}
	for _, d := range ds {
		if len(d.Lines) == 0 || len(d.Lines) > digestLinesPerBlock {
			t.Fatalf("lines per block out of range: %d", len(d.Lines))
		}
		for _, l := range d.Lines {
			src := byID[l.TurnID]
			if src.Role != "user" || !strings.Contains(src.Content, strings.TrimSuffix(l.Quote, "…")) {
				t.Fatalf("quote %q is not an exact substring of user turn %s", l.Quote, l.TurnID)
			}
			if strings.Contains(l.Quote, "GENERATED") || strings.Contains(l.Quote, "More detail") {
				t.Fatalf("digest must quote the first sentence of user turns only: %q", l.Quote)
			}
		}
		if !VerifyDigest(turns, d) {
			t.Fatal("fresh digest must verify")
		}
	}
}

func TestDigestProvenanceDetectsEditsAndDeletions(t *testing.T) {
	turns := digestSession(40)
	d := BuildDigests(turns)[0]
	edited := append([]Turn(nil), turns...)
	for i := range edited {
		if edited[i].ID == d.SourceTurns[0] {
			edited[i].Content += " (edited)"
		}
	}
	if VerifyDigest(edited, d) {
		t.Fatal("an edited source turn must make the digest stale")
	}
	deleted := []Turn{}
	for _, tr := range turns {
		if tr.ID != d.Lines[0].TurnID {
			deleted = append(deleted, tr)
		}
	}
	if VerifyDigest(deleted, d) {
		t.Fatal("a deleted source turn must make the digest stale")
	}
	for _, nd := range BuildDigests(deleted) {
		for _, l := range nd.Lines {
			if l.TurnID == d.Lines[0].TurnID {
				t.Fatal("a deleted turn must never be quoted again (derived, never stored)")
			}
		}
	}
}

func TestAssemblyPlacesDigestsInTheSummariesShare(t *testing.T) {
	turns := digestSession(120)
	plan, err := AssembleContext(context.Background(), turns, "remind me about the irrigation plan", "sys", 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Budget.Summaries == 0 || plan.Budget.Redistributed != 0 || len(plan.Digests) == 0 {
		t.Fatalf("expected digests in the summaries share: %+v, %d digests", plan.Budget, len(plan.Digests))
	}
	if plan.SummaryTokens > plan.Budget.Summaries {
		t.Fatalf("summary tokens %d exceed share %d", plan.SummaryTokens, plan.Budget.Summaries)
	}
	total := plan.Budget.System + plan.CurrentTokens + plan.RecentTokens + plan.RetrievedTokens + plan.SummaryTokens + plan.MaxTokens
	if total > 1024 {
		t.Fatalf("request exceeds the context: %d", total)
	}
	if !strings.Contains(plan.System, "EXTRACTIVE") || !strings.Contains(plan.System, "sha256:") {
		t.Fatalf("digest block missing or unlabeled:\n%s", plan.System)
	}
	recent := map[string]bool{}
	for _, id := range plan.RecentTurnIDs {
		recent[id] = true
	}
	for _, d := range plan.Digests {
		for _, id := range d.SourceTurns {
			if recent[id] {
				t.Fatalf("digest covers recent turn %s (must be older than the recent window)", id)
			}
		}
	}
	meta := plan.metadata()
	if meta["memory_digest_contract"] != digestContract || len(meta["memory_digests"].([]map[string]any)) != len(plan.Digests) {
		t.Fatalf("digest disclosure missing: %v", meta)
	}
}

func TestShortSessionsKeepTheRedistributedBudget(t *testing.T) {
	plan, err := AssembleContext(context.Background(), digestSession(4), "hello", "sys", 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Digests) != 0 || plan.Budget.Summaries != 0 || plan.Budget.Redistributed == 0 {
		t.Fatalf("no older history: summaries share must be redistributed, got %+v", plan.Budget)
	}
}
