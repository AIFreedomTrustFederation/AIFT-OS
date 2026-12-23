package uxi

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// First bounded retrieval slice of aift.memory.fibonacci.v1. Durable turns
// remain authoritative; there is no new store or model-generated summary.
const (
	recallMaxTurns      = 4096
	recallMaxRunes      = 8192
	recallMaxQueryRunes = 128
	recallMaxHits       = 5
	recallExcerptRunes  = 256
)

type recallHit struct {
	id, role, excerpt string
	age, band, score  int
}

type recallResult struct {
	hits                      []recallHit
	scanned, omitted, limited int
	invalidQuery              bool
}

func recallCommand(content string) (string, bool) {
	fields := strings.Fields(content)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/recall") {
		return "", false
	}
	return strings.Join(fields[1:], " "), true
}

// fibonacciAgeBand groups distance from the newest persisted turn into
// 1,2,3,5,8,... age boundaries. This is scheduling metadata, not relevance
// or trust evidence. The bounded input prevents integer overflow.
func fibonacciAgeBand(age int) int {
	a, b := 1, 2
	for a < age {
		a, b = b, a+b
	}
	return a
}

func recallWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// recallSession only reads the session already authorized by the caller.
// Recalled text is displayed to the user, not inserted into a system prompt.
func recallSession(turns []Turn, query string) recallResult {
	res := recallResult{}
	if len([]rune(query)) > recallMaxQueryRunes {
		res.invalidQuery = true
		return res
	}
	terms := map[string]bool{}
	for _, word := range recallWords(query) {
		terms[word] = true
	}
	if len(terms) == 0 || len(terms) > 8 {
		res.invalidQuery = true
		return res
	}
	start := len(turns) - recallMaxTurns
	if start < 0 {
		start = 0
	}
	res.omitted = start
	for i := len(turns) - 1; i >= start; i-- {
		turn := turns[i]
		res.scanned++
		if turn.ID == "" || (turn.Role != "user" && turn.Role != "assistant") {
			continue
		}
		// Never recursively index the generated recall transcript or its command.
		if _, ok := recallCommand(turn.Content); turn.Role == "user" && ok {
			continue
		}
		if turn.Metadata != nil && turn.Metadata["mode"] == "deterministic-memory-recall" {
			continue
		}
		runes := []rune(turn.Content)
		if len(runes) > recallMaxRunes {
			runes = runes[:recallMaxRunes]
			res.limited++
		}
		found := map[string]bool{}
		first := -1
		for j := 0; j < len(runes); {
			if !unicode.IsLetter(runes[j]) && !unicode.IsNumber(runes[j]) {
				j++
				continue
			}
			k := j + 1
			for k < len(runes) && (unicode.IsLetter(runes[k]) || unicode.IsNumber(runes[k])) {
				k++
			}
			word := strings.ToLower(string(runes[j:k]))
			if terms[word] {
				found[word] = true
				if first == -1 {
					first = j
				}
			}
			j = k
		}
		if first < 0 {
			continue
		}
		left := first - 64
		if left < 0 {
			left = 0
		}
		right := left + recallExcerptRunes
		if right > len(runes) {
			right = len(runes)
		}
		excerpt := string(runes[left:right])
		if left > 0 {
			excerpt = "…" + excerpt
		}
		if right < len(runes) || len([]rune(turn.Content)) > len(runes) {
			excerpt += "…"
		}
		age := len(turns) - i
		res.hits = append(res.hits, recallHit{id: turn.ID, role: turn.Role, excerpt: excerpt,
			age: age, band: fibonacciAgeBand(age), score: len(found)})
	}
	sort.SliceStable(res.hits, func(i, j int) bool {
		if res.hits[i].score != res.hits[j].score {
			return res.hits[i].score > res.hits[j].score
		}
		return res.hits[i].age < res.hits[j].age
	})
	if len(res.hits) > recallMaxHits {
		res.hits = res.hits[:recallMaxHits]
	}
	return res
}

func (r recallResult) sourceIDs() []string {
	ids := make([]string, 0, len(r.hits))
	for _, h := range r.hits {
		ids = append(ids, h.id)
	}
	return ids
}

func (r recallResult) answer() string {
	if r.invalidQuery {
		return "Use /recall followed by 1–8 distinct search words (up to 128 characters)."
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Local session recall — exact stored excerpts, not verified facts or new AI inference. Scanned %d turns; %d older turns outside the scan limit; %d long turns searched only in their first 8192 characters. Up to five matches.", r.scanned, r.omitted, r.limited)
	if len(r.hits) == 0 {
		out.WriteString("\nNo matching excerpt in the searched material.")
	}
	for _, h := range r.hits {
		fmt.Fprintf(&out, "\n\nSource turn %s (%s, age band %d):\n%s", h.id, h.role, h.band, h.excerpt)
	}
	return out.String()
}
