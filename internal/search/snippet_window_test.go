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
	snippet := cutText(strings.Join(strings.Fields(text[start:]), " "), snippetRunes)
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

func TestSnippetQuotedPhraseAcrossLongWhitespace(t *testing.T) {
	terms, ok := parseQuery(`"alpha beta"`)
	if !ok {
		t.Fatal("query refused")
	}
	for _, gap := range []string{" ", "\t", "\n", "\u2003", "\u0085"} {
		for _, lead := range []string{"", strings.Repeat("other ", 90)} {
			text := lead + "alpha" + strings.Repeat(gap, snippetRunes*4+100) + "beta"
			got, count := snippetFor(text, terms)
			if count != 1 || !strings.Contains(got, "alpha beta") || utf8.RuneCountInString(got) > snippetRunes+2 {
				t.Errorf("gap %q: (%q,%d)", gap, got, count)
			}
		}
	}
}

func TestSnippetExcerptMatchesFullWhitespaceNormalization(t *testing.T) {
	for _, text := range []string{
		strings.Repeat(" ", 100000) + "end",
		"start" + strings.Repeat("\u2003", 100000) + "end",
		strings.Repeat("雪", snippetRunes) + strings.Repeat("\t", 5000),
		strings.Repeat("🙂", snippetRunes) + strings.Repeat("\u0085", 5000) + "end",
		strings.Repeat("a", snippetRunes-1) + strings.Repeat(" ", 5000) + "b" + "c",
		strings.Repeat("a ", snippetRunes) + "end",
		"alpha\xff" + strings.Repeat("  ", 10000) + "beta",
	} {
		want := cutText(strings.Join(strings.Fields(text), " "), snippetRunes)
		if got := snippetExcerpt(text); got != want {
			t.Fatalf("excerpt (%q), want (%q)", got, want)
		}
	}
}
