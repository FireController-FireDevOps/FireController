package search

import (
	"math/rand"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// Reference the previous exhaustive scan, including the first matching
// position's byte offset and duplicate query terms' independent identities.
func exhaustiveSnippetFor(text string, terms []term) (string, int) {
	type place struct{ start, runeStart, term int }
	var places []place
	words := splitWords(text)
	for i := range words {
		for n, t := range terms {
			if t.at(words[i:]) {
				places = append(places, place{words[i].start, words[i].runeStart, n})
			}
		}
	}
	best, most := 0, 0
	for i, first := range places {
		held := map[int]bool{}
		for _, p := range places[i:] {
			if p.runeStart-first.runeStart > snippetRunes*3/4 {
				break
			}
			held[p.term] = true
		}
		if len(held) > most {
			best, most = first.start, len(held)
		}
	}
	start := best
	if best > 0 {
		for back := 0; start > 0 && back < snippetRunes/5; back++ {
			_, size := utf8.DecodeLastRuneInString(text[:start])
			start -= size
		}
		if start > 0 {
			if space := strings.IndexFunc(text[start:best], unicode.IsSpace); space >= 0 {
				start += space
			}
		}
	}
	snippet := cutText(strings.Join(strings.Fields(text[start:min(len(text), start+snippetRunes*4+utf8.UTFMax)]), " "), snippetRunes)
	snippet = strings.ToValidUTF8(snippet, "")
	if start > 0 {
		snippet = "…" + snippet
	}
	return snippet, most
}

func TestSnippetWindowMatchesExhaustiveReference(t *testing.T) {
	queries := []string{"alpha alpha beta", `"alpha beta" alpha beta`, "a a a", "cafe μ", "雪 beta", "missing", "alpha b a b", `"a b" "a b" a`}
	compare := func(text, query string) {
		t.Helper()
		terms, ok := parseQuery(query)
		if !ok {
			t.Fatalf("query refused %q", query)
		}
		want, count := exhaustiveSnippetFor(text, terms)
		got, most := snippetFor(text, terms)
		if got != want || most != count {
			t.Fatalf("query %q: snippet (%q,%d), want (%q,%d)", query, got, most, want, count)
		}
	}
	for _, query := range queries {
		for _, gap := range []int{0, 1, snippetRunes*3/4 - 7, snippetRunes*3/4 - 6, snippetRunes*3/4 - 5, snippetRunes * 3 / 4, snippetRunes} {
			compare("alpha "+strings.Repeat("雪", gap)+" beta "+strings.Repeat("🙂", gap)+" alpha beta", query)
		}
	}
	random := rand.New(rand.NewSource(287))
	alphabet := []string{"alpha", "alphas", "beta", "b", "a", "雪", "🙂", "μ", "µ", "café", "cafe", "\u0301", " ", "\t", "\n", "-", " "}
	for range 250 {
		var text strings.Builder
		for range 80 + random.Intn(200) {
			text.WriteString(alphabet[random.Intn(len(alphabet))])
		}
		compare(text.String(), queries[random.Intn(len(queries))])
	}
}

func repeatedSnippetTerms(t testing.TB) (string, []term) {
	t.Helper()
	text := strings.Repeat("a ", 16*1024-1) + "b"
	terms, ok := parseQuery("a a a a a a a a a a a b")
	if !ok {
		t.Fatal("adversarial query refused")
	}
	return text, terms
}

func TestSnippetWindowMaximumRepeatedBrief(t *testing.T) {
	text, terms := repeatedSnippetTerms(t)
	got, most := snippetFor(text, terms)
	if most != len(terms) || !strings.Contains(got, "b") || !strings.HasPrefix(got, "…") {
		t.Fatalf("adversarial best snippet %d %q", most, got)
	}
}

func BenchmarkSnippetWindowMaximumRepeatedBrief(b *testing.B) {
	text, terms := repeatedSnippetTerms(b)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = snippetFor(text, terms)
	}
}
