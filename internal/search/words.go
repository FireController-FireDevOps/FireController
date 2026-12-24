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

// prefix says whether longer words match too. A one-code-point folded word
// matches only itself; phrases are exact regardless of length.
func (t term) prefix() bool {
	return !t.phrase && len(t.words) == 1 && utf8.RuneCountInString(t.words[0]) > 1
}

func parseQuery(query string) (terms []term, ok bool) {
	if len(query) > maxQueryBytes || !utf8.ValidString(query) {
		return nil, false
	}
	sections := strings.Split(query, `"`)
	for i, section := range sections {
		words := splitWords(section)
		if len(words) == 0 {
			continue
		}
		// Only a closed quoted section is an ordered phrase. Every unquoted
		// token is independent, including words separated by punctuation,
		// emoji or non-ASCII whitespace within a whitespace-delimited field.
		if i%2 == 1 && i < len(sections)-1 {
			phrase := make([]string, 0, len(words))
			for _, w := range words {
				phrase = append(phrase, w.text)
			}
			terms = append(terms, term{phrase, true})
			continue
		}
		for _, w := range words {
			terms = append(terms, term{[]string{w.text}, false})
		}
	}
	return terms, len(terms) > 0 && len(terms) <= maxTerms
}

// match is the FTS5 expression for the terms. Every token holds only letters,
// numbers or private-use characters and is quoted, so no input is query syntax.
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

// unicode61 removes a defined set of Latin accents, not arbitrary Unicode
// normalization. In default mode a single precomposed letter with multiple
// accents (for example ộ) is deliberately not folded to ASCII. Keep these
// groups in step with webapp/src/search-words.ts and the real SQLite test.
var latinFoldGroups = []string{
	"aÀÁÂÃÄÅàáâãäåĀāĂăĄąǍǎȀȁȂȃȦȧḀḁẠạẢả",
	"bḂḃḄḅḆḇ",
	"cÇçĆćĈĉĊċČč",
	"dĎďḊḋḌḍḎḏḐḑḒḓ",
	"eÈÉÊËèéêëĒēĔĕĖėĘęĚěȄȅȆȇȨȩḘḙḚḛẸẹẺẻẼẽ",
	"fḞḟ",
	"gĜĝĞğĠġĢģǦǧǴǵḠḡ",
	"hĤĥȞȟḢḣḤḥḦḧḨḩḪḫẖ",
	"iÌÍÎÏìíîïĨĩĪīĬĭĮįİǏǐȈȉȊȋḬḭỈỉỊị",
	"jĴĵǰ",
	"kĶķǨǩḰḱḲḳḴḵ",
	"lĹĺĻļĽľḶḷḺḻḼḽ",
	"mḾḿṀṁṂṃ",
	"nÑñŃńŅņŇňǸǹṄṅṆṇṈṉṊṋ",
	"oÒÓÔÕÖòóôõöŌōŎŏŐőƠơǑǒǪǫȌȍȎȏȮȯỌọỎỏ",
	"pṔṕṖṗ",
	"rŔŕŖŗŘřȐȑȒȓṘṙṚṛṞṟ",
	"sŚśŜŝŞşŠšſȘșṠṡṢṣẛ",
	"tŢţŤťȚțṪṫṬṭṮṯṰṱẗ",
	"uÙÚÛÜùúûüŨũŪūŬŭŮůŰűŲųƯưǓǔȔȕȖȗṲṳṴṵṶṷỤụỦủ",
	"vṼṽṾṿ",
	"wŴŵẀẁẂẃẄẅẆẇẈẉẘ",
	"xẊẋẌẍ",
	"yÝýÿŶŷŸȲȳẎẏẙỲỳỴỵỶỷỸỹ",
	"zŹźŻżŽžẐẑẒẓẔẕ",
}
var latinFold = func() map[rune]rune {
	fold := make(map[rune]rune)
	for _, group := range latinFoldGroups {
		letters := []rune(group)
		for _, r := range letters[1:] {
			fold[r] = letters[0]
		}
	}
	return fold
}()

// unicode61 has the Unicode 6.1 simple fold, not today's lowercase map.
// Keep its remaining case aliases and the code points whose newer lowercase
// mapping it does not recognize. The ranges (first, last, stride) come from
// comparing all cased letters/numbers with the actual pinned SQLite vocabulary
// in TestWordFoldMatchesSQLiteUnicode61; mirror them in search-words.ts.
var unicode61CaseOverrides = func() map[rune]rune {
	fold := map[rune]rune{
		'µ': 'μ',
		'ς': 'σ',
		'ϐ': 'β',
		'ϑ': 'θ',
		'ϕ': 'φ',
		'ϖ': 'π',
		'ϰ': 'κ',
		'ϱ': 'ρ',
		'ϵ': 'ε',
		'ι': 'ι',
		'Å': 'a',
	}
	for _, r := range [][3]rune{
		{0x37f, 0x37f, 1},
		{0x528, 0x52e, 2},
		{0x1c89, 0x1c89, 1},
		{0x1c90, 0x1cba, 1},
		{0x1cbd, 0x1cbf, 1},
		{0x2c2f, 0x2c2f, 1},
		{0xa698, 0xa69a, 2},
		{0xa796, 0xa79e, 2},
		{0xa7ab, 0xa7ae, 1},
		{0xa7b0, 0xa7b4, 1},
		{0xa7b6, 0xa7c4, 2},
		{0xa7c5, 0xa7c7, 1},
		{0xa7c9, 0xa7cb, 2},
		{0xa7cc, 0xa7dc, 2},
		{0xa7f5, 0xa7f5, 1},
		{0x104b0, 0x104d3, 1},
		{0x10570, 0x1057a, 1},
		{0x1057c, 0x1058a, 1},
		{0x1058c, 0x10592, 1},
		{0x10594, 0x10595, 1},
		{0x10c80, 0x10cb2, 1},
		{0x10d50, 0x10d65, 1},
		{0x118a0, 0x118bf, 1},
		{0x16e40, 0x16e5f, 1},
		{0x16ea0, 0x16eb8, 1},
		{0x1e900, 0x1e921, 1},
	} {
		for ch := r[0]; ch <= r[1]; ch += r[2] {
			fold[ch] = ch
		}
	}
	return fold
}()

// The unicode61 tokenizer consumes these combining diacritics within a
// token and skips them otherwise. Other marks act as separators.
func searchDiacritic(r rune) bool {
	return (r >= 0x300 && r <= 0x304) || (r >= 0x306 && r <= 0x30c) ||
		r == 0x30f || r == 0x311 || r == 0x31b ||
		(r >= 0x323 && r <= 0x328) || r == 0x32d || r == 0x32e ||
		r == 0x330 || r == 0x331
}

func foldSearchRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}
	if to, ok := latinFold[r]; ok {
		return to
	}
	if to, ok := unicode61CaseOverrides[r]; ok {
		return to
	}
	if unicode.Is(unicode.Cherokee, r) {
		// Cherokee acquired lowercase forms after Unicode 6.1. SQLite
		// unicode61 preserves their original case.
		return r
	}
	return unicode.ToLower(r)
}

func searchTokenRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r)
}

func foldSearchWord(text string) string {
	var folded strings.Builder
	for _, r := range text {
		if !searchDiacritic(r) {
			folded.WriteRune(foldSearchRune(r))
		}
	}
	return folded.String()
}

// indexText prepares the same folded words that splitWords uses for queries
// and snippets. Modern letters, numbers and private-use characters form words;
// punctuation, emoji and other symbols separate them. SQLite's older unicode61
// categories would instead swallow some newer emoji into neighboring words.
// The ASCII FTS tokenizer only splits the ASCII separators and folds ASCII
// case, so it preserves this prepared non-ASCII word stream. Pure ASCII text
// already has identical boundaries and case in that tokenizer and needs no
// copy. Build other text in one pass, without allocating one word per token.
func indexText(text string) string {
	for i := 0; i < len(text); i++ {
		if text[i] >= utf8.RuneSelf {
			return preparedWords(text)
		}
	}
	return text
}

func preparedWords(text string) string {
	var folded strings.Builder
	folded.Grow(len(text))
	inWord := false
	for _, r := range text {
		if searchTokenRune(r) {
			if !inWord && folded.Len() != 0 {
				folded.WriteByte(' ')
			}
			folded.WriteRune(foldSearchRune(r))
			inWord = true
		} else if !searchDiacritic(r) {
			inWord = false
		}
	}
	return folded.String()
}

// splitWords follows modern Unicode token boundaries and preserves the
// unicode61-compatible comparison fold, leaving source byte/rune offsets intact
// for the snippet. Keep boundaries and folding in step with indexText and the
// browser's search-words.ts.
func splitWords(text string) (words []word) {
	start, runeStart, position := -1, 0, 0
	for i, r := range text {
		if searchTokenRune(r) {
			if start < 0 {
				start, runeStart = i, position
			}
		} else if !searchDiacritic(r) && start >= 0 {
			words = append(words, word{foldSearchWord(text[start:i]), start, i, runeStart})
			start = -1
		}
		position++
	}
	if start >= 0 {
		words = append(words, word{foldSearchWord(text[start:]), start, len(text), runeStart})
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
	// Count distinct term identities in the same inclusive rune window.
	// Both ends move only forward; removing a place leaves any other
	// occurrence of that term in the window counted. Duplicate query
	// terms have separate identities, just as in the original scan.
	counts := make([]int, len(terms))
	held, right := 0, 0
	for _, first := range places {
		for right < len(places) && places[right].runeStart-first.runeStart <= span {
			term := places[right].term
			if counts[term] == 0 {
				held++
			}
			counts[term]++
			right++
		}
		if held > most {
			best, most = first.start, held
			if most == len(terms) {
				break // The first maximum already holds every query term.
			}
		}
		counts[first.term]--
		if counts[first.term] == 0 {
			held--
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
	snippet := snippetExcerpt(text[start:])
	snippet = strings.ToValidUTF8(snippet, "")
	if start > 0 {
		snippet = "…" + snippet
	}
	return snippet, most
}

// Collapse whitespace before applying the display budget. A matching phrase
// can span an arbitrarily long run of source whitespace. The output prefix is
// bounded by the normalized rune budget, not by the raw byte offset; only one
// additional rune is needed to distinguish a complete snippet from truncation.
func snippetExcerpt(text string) string {
	var out strings.Builder
	count := 0
	space := false
	for len(text) > 0 && count <= snippetRunes {
		r, size := utf8.DecodeRuneInString(text)
		if unicode.IsSpace(r) {
			space = count > 0
		} else {
			if space {
				out.WriteByte(' ')
				count++
				space = false
			}
			if count <= snippetRunes {
				// Keep original bytes so the caller's existing invalid-UTF-8
				// cleanup remains identical to strings.Fields plus cutText.
				out.WriteString(text[:size])
				count++
			}
		}
		text = text[size:]
	}
	return cutText(out.String(), snippetRunes)
}

var (
	markupTags  = regexp.MustCompile(`^</?[a-zA-Z][^<>\n]*>`)
	markupLinks = regexp.MustCompile(`^\[([^\[\]\n]*)\]\([^()\s]*\)`)
)

// Equal-length backtick runs delimit code spans. Link each run to its next
// equal-length run once, avoiding repeated scans of unmatched delimiters.
// An empty line ends an inline paragraph.
func codeSpanEnds(text string) map[int]int {
	next := make(map[int]int)
	previous := make(map[int]int)
	lineOnlySpace := false
	for i := 0; i < len(text); {
		switch text[i] {
		case '\n':
			if lineOnlySpace {
				clear(previous)
			}
			lineOnlySpace = true
		case ' ', '\t', '\r':
		case '`':
			end := i + 1
			for end < len(text) && text[end] == '`' {
				end++
			}
			if opening, ok := previous[end-i]; ok {
				next[opening] = i
			}
			previous[end-i] = i
			lineOnlySpace = false
			i = end
			continue
		default:
			lineOnlySpace = false
		}
		i++
	}
	return next
}

func escapedDelimiter(text string, at int) bool {
	backslashes := 0
	for i := at - 1; i >= 0 && text[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 != 0
}

// Strip the existing limited markup only outside literal code. A real HTML
// comment consumes its contents before any code delimiters inside it can be
// interpreted. Keep the original spacing around removed markup.
func stripSnippetMarkup(text string, links bool) string {
	if !strings.ContainsAny(text, "<*[`") {
		return text
	}
	out, _ := stripSnippetRange(text, 0, len(text), codeSpanEnds(text), strings.LastIndex(text, "-->"), links)
	return out
}

// A prospective link label must be parsed against the original text, not a
// sliced copy: a literal span or comment may cross the apparent closing ']'
// and make the proposed link invalid. Reject only that candidate and let the
// outer scan consume the original construct. Labels cannot nest links here.
func stripSnippetRange(text string, start, limit int, ends map[int]int, lastCommentEnd int, links bool) (string, bool) {
	var out strings.Builder
	out.Grow(limit - start)
	for i := start; i < limit; {
		switch text[i] {
		case '`':
			end := i + 1
			for end < len(text) && text[end] == '`' {
				end++
			}
			if closeAt, ok := ends[i]; ok && !escapedDelimiter(text, i) {
				if closeAt+end-i > limit {
					return "", false
				}
				content := text[end:closeAt]
				content = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", " "), "\r", " "), "\n", " ")
				if strings.HasPrefix(content, " ") && strings.HasSuffix(content, " ") && strings.Trim(content, " ") != "" {
					content = content[1 : len(content)-1]
				}
				out.WriteString(content)
				i = closeAt + end - i
				continue
			}
			out.WriteString(text[i:end])
			i = end
			continue
		case '<':
			if strings.HasPrefix(text[i:], "<!--") && lastCommentEnd >= i+4 && !escapedDelimiter(text, i) {
				end := i + 4 + strings.Index(text[i+4:], "-->") + 3
				if end > limit {
					return "", false
				}
				i = end
				continue
			}
			if tag := markupTags.FindStringIndex(text[i:]); tag != nil && !escapedDelimiter(text, i) {
				if i+tag[1] > limit {
					return "", false
				}
				i += tag[1]
				continue
			}
		case '*':
			if strings.HasPrefix(text[i:], "**") && !escapedDelimiter(text, i) {
				i += 2
				continue
			}
		case '[':
			if links && !escapedDelimiter(text, i) {
				if link := markupLinks.FindStringSubmatchIndex(text[i:]); link != nil {
					label, complete := stripSnippetRange(text, i+link[2], i+link[3], ends, lastCommentEnd, false)
					if complete {
						out.WriteString(label)
						i += link[1]
						continue
					}
				}
			}
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String(), true
}

// plainText drops the Markdown and HTML that would crowd a short snippet, and
// a leading copy of the title.
func plainText(text, title string) string {
	text = strings.TrimSpace(stripSnippetMarkup(text, true))
	title = strings.TrimSpace(stripSnippetMarkup(title, false))
	if rest, ok := strings.CutPrefix(text, title); ok && title != "" {
		next, _ := utf8.DecodeRuneInString(rest)
		if rest == "" || unicode.IsSpace(next) {
			return strings.TrimSpace(rest)
		}
	}
	return text
}
