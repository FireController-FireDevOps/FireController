package search

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxQueryBytes = 200
	maxTerms      = 12
	snippetRunes  = 240
)

// term is one word of the query, or one quoted phrase. A word also matches
// longer words that start with it; a phrase matches exactly.
type term struct {
	words  []string
	phrase bool
}

// prefix says whether longer words match too. A single letter matches only
// itself, as nearly every record has a word that starts with it.
func (t term) prefix() bool {
	return !t.phrase && utf8.RuneCountInString(t.words[len(t.words)-1]) > 1
}

func parseQuery(query string) (terms []term, ok bool) {
	if len(query) > maxQueryBytes || !utf8.ValidString(query) {
		return nil, false
	}
	add := func(text string, phrase bool) {
		var words []string
		for _, w := range splitWords(text) {
			words = append(words, w.text)
		}
		if len(words) > 0 {
			terms = append(terms, term{words, phrase})
		}
	}
	for i, section := range strings.Split(query, `"`) {
		// An odd section is inside quotes, unless its closing quote is missing.
		if i%2 == 1 && strings.Count(query, `"`) > i {
			add(section, true)
			continue
		}
		for _, word := range strings.Fields(section) {
			add(word, false)
		}
	}
	return terms, len(terms) > 0 && len(terms) <= maxTerms
}

// match is the FTS5 expression for the terms. Every word holds only letters
// and digits and is quoted, so nothing typed is read as query syntax.
func match(terms []term) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		quoted := `"` + strings.Join(t.words, " ") + `"`
		if parts[i] = quoted; t.prefix() {
			// Naming the whole word as well ranks it above longer ones.
			parts[i] = "(" + quoted + " OR " + quoted + "*)"
		}
	}
	return strings.Join(parts, " AND ")
}

type word struct {
	text       string
	start, end int
	runeStart  int
}

// splitWords follows the index's unicode61 rules: letters, digits and marks
// make words, and everything else separates them.
func splitWords(text string) (words []word) {
	start, runeStart, position := -1, 0, 0
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Co, r) {
			if start < 0 {
				start, runeStart = i, position
			}
		} else if start >= 0 {
			words = append(words, word{strings.ToLower(text[start:i]), start, i, runeStart})
			start = -1
		}
		position++
	}
	if start >= 0 {
		words = append(words, word{strings.ToLower(text[start:]), start, len(text), runeStart})
	}
	return words
}

func (t term) at(words []word) bool {
	if len(words) < len(t.words) {
		return false
	}
	for i, want := range t.words {
		got := words[i].text
		if got != want && (!t.prefix() || i < len(t.words)-1 || !strings.HasPrefix(got, want)) {
			return false
		}
	}
	return true
}

// snippetFor cuts the stretch of text that holds the most terms, and says how
// many it holds. Without any it returns the start of the text.
func snippetFor(text string, terms []term) (string, int) {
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
	const span = snippetRunes * 3 / 4
	best, most := 0, 0
	for i, first := range places {
		held := map[int]bool{}
		for _, p := range places[i:] {
			if p.runeStart-first.runeStart > span {
				break
			}
			held[p.term] = true
		}
		if len(held) > most {
			best, most = first.start, len(held)
		}
	}
	start := best
	if best > 0 { // Lead in with a few words of context.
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

var (
	markupTags  = regexp.MustCompile(`</?[a-zA-Z][^<>\n]*>|\*\*|<!--.*?-->`)
	markupLinks = regexp.MustCompile(`\[([^\[\]\n]*)\]\([^()\s]*\)`)
)

// plainText drops the Markdown and HTML that would crowd a short snippet, and
// a leading copy of the title.
func plainText(text, title string) string {
	text = strings.TrimSpace(markupTags.ReplaceAllString(markupLinks.ReplaceAllString(text, "$1"), ""))
	title = strings.TrimSpace(markupTags.ReplaceAllString(strings.TrimSuffix(title, "…"), ""))
	if rest, ok := strings.CutPrefix(text, title); ok && title != "" {
		return strings.TrimSpace(rest)
	}
	return text
}
