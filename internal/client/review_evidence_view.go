package client

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReviewEvidenceViewOptions selects an agent-sized view of retained evidence.
// The zero value returns the full evidence unchanged.
type ReviewEvidenceViewOptions struct {
	FindingFrom  int
	FindingLimit int // zero means every finding from FindingFrom
	Compact      bool
}

// Active reports whether the options select anything other than the full evidence.
func (o ReviewEvidenceViewOptions) Active() bool {
	return o.FindingFrom > 0 || o.FindingLimit > 0 || o.Compact
}

type ReviewEvidenceViewInfo struct {
	FindingFrom        int    `json:"finding_from"`
	FindingsReturned   int    `json:"findings_returned"`
	FindingsTotal      int    `json:"findings_total"`
	NextFindingFrom    *int   `json:"next_finding_from,omitempty"`
	Compact            bool   `json:"compact"`
	ReviewedFilesTotal int    `json:"reviewed_files_total"`
	Note               string `json:"note"`
}

// ReviewEvidenceView is retained evidence with a selected finding page. It is a
// read-side view only: stored evidence and finding indexes are unchanged.
type ReviewEvidenceView struct {
	ReviewEvidence
	View ReviewEvidenceViewInfo `json:"view"`
}

var (
	agentPromptBlock = regexp.MustCompile(`(?s)<!-- ai-agent-prompt:start -->.*?<!-- ai-agent-prompt:end -->`)
	htmlComment      = regexp.MustCompile(`(?s)<!--.*?-->`)
	// Remove only picture markup, keeping prose separators and physical
	// line boundaries. Preserve the established removal of redundant horizontal
	// padding after leading bold severity icons and whitespace.
	pictureTag       = regexp.MustCompile(`(?s)(\*\*|[ \t])(?:<picture>.*?</picture>)+[ \t]?|<picture>.*?</picture>`)
	extraBlankLines  = regexp.MustCompile(`\n{3,}`)
	htmlPreCodeStart = regexp.MustCompile(`^<pre><code(?: class="language-[\w-]+")?>`)
)

// htmlItemParts are the pieces of a finding CodeRabbit wrote as one HTML list
// item with a <div> per paragraph (FireController #236, 24 Dec 2026).
// Code openers use cached closer searches instead of regex suffix scans.
// The empty pre-code capture marks the body start; its end is set below.
var htmlItemParts = regexp.MustCompile("(?s)```.*?```" +
	`|<pre><code(?: class="language-([\w-]+)")?>()` +
	`|<code>` +
	`|<a href="([^"<>\s]+)">([^<>]*)</a>` +
	`|\s*</?(?:ol|ul|li)>\s*|<hr>|</?(?:div|details|summary|strong|em|code)>|(?i:(</?(?:ol|ul|li|div|details|summary|strong|em|pre)[\s/>]))|&(?:#[0-9]+|#[xX][0-9A-Fa-f]+|[A-Za-z][A-Za-z0-9]*);`)

// unwrapHTMLItem writes only that exact shape as the Markdown CodeRabbit's
// other findings use. Escaped tags in the prose stay as the text they stand for.
// Tag-shaped text reaching raw prose was not consumed by the supported
// converter. A retained HTML container may prevent converted Markdown
// from being interpreted; reject mixed raw tags and semantic conversion.
var unconvertedHTMLTag = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9:-]*(?:[\s/>]|$)`)

func unwrapHTMLItem(detail, protectedPrefix string) (string, bool) {
	const maxDepth = 64
	const maxOutput = 4 << 20
	if !strings.HasPrefix(detail, "<li><div>") {
		return detail, true
	}
	var out strings.Builder
	exceeded, unsafeBoundary := false, false
	const (
		noEmphasisBoundary = iota
		afterEmphasisOpen
		afterEmphasisClose
	)
	pendingBoundary := noEmphasisBoundary
	outerBoundary := func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	}
	write := func(text string) {
		// Check the next actual output rune, not the next raw HTML tag,
		// which might be removed or converted into a different boundary.
		if text != "" && pendingBoundary != noEmphasisBoundary {
			next, _ := utf8.DecodeRuneInString(text)
			if pendingBoundary == afterEmphasisOpen && unicode.IsSpace(next) ||
				pendingBoundary == afterEmphasisClose && !outerBoundary(next) {
				unsafeBoundary = true
			}
			pendingBoundary = noEmphasisBoundary
		}
		if exceeded || len(text) > maxOutput-out.Len() {
			exceeded = true
			return
		}
		out.WriteString(text)
	}
	// Raw HTML text has literal backslashes. Markdown decodes a pair
	// into one, so emit two pairs for each literal pair, without touching
	// protected code, entity text, generated markup, or link handling.
	// Single backslashes keep the existing ambiguous-prose checks.
	writeProse := func(text string) {
		pairs := strings.Count(text, "\\\\")
		if len(text) > maxOutput-out.Len() || pairs > (maxOutput-out.Len()-len(text))/2 {
			exceeded = true
			return
		}
		write(strings.ReplaceAll(text, "\\\\", "\\\\\\\\"))
	}
	from := 0
	type htmlList struct {
		ordered   bool
		items     int
		itemStart int // end of the marker for the current open item; -1 otherwise
	}
	var inlineCloser, preCloser htmlCloser
	var lists []htmlList // the open lists, outermost first
	// Track the last completed list at its parent depth. Blank emitted
	// lines, including removed separators, cannot prove distinct lists
	// of the same kind remain separate after conversion.
	lastClosedDepth, lastClosedAt := -1, 0
	lastClosedOrdered := false
	innerEnd := -1 // where the last list inside another one ended
	blockEnded := false
	strongOpen, emOpen := false, false
	unconvertedTag, convertedMarkup := false, false
	ambiguousProse := func(text string) bool {
		// Only the converter's explicit list transitions and emitted
		// continuation indentation can establish item membership.
		// Do not infer lazy or multiline raw-text continuation.
		if len(lists) > 0 && strings.TrimSpace(text) != "" &&
			(lists[len(lists)-1].itemStart < 0 || strings.ContainsAny(text, "\r\n")) {
			return true
		}
		// Raw delimiter punctuation in HTML prose is literal even outside
		// an HTML emphasis element. Unwrapping it can create Markdown
		// emphasis, links or reference definitions. Keep the original on
		// ambiguity; generated Markdown and protected code bypass this check.
		// The collision-safe marker prefix itself can contain an underscore.
		if strings.ContainsRune(protectedPrefix, '_') {
			text = strings.ReplaceAll(text, protectedPrefix, "")
		}
		if unconvertedHTMLTag.MatchString(text) {
			unconvertedTag = true
		}
		if strings.ContainsAny(text, "*_[]") {
			return true
		}
		// A literal HTML backslash before ordinary punctuation would be
		// interpreted as a Markdown escape. Keep the original wrapper.
		for i := 0; i+1 < len(text); i++ {
			if text[i] == '\\' && strings.ContainsRune("!\"#$%&'()+,-./:;<=>?@^`{|}~\r\n", rune(text[i+1])) {
				return true
			}
		}
		// Raw prose must not turn into a Markdown block after the HTML
		// wrapper is removed. Generated markup and quoted code do not
		// pass through this raw-text check.
		for line := range strings.SplitSeq(text, "\n") {
			body := strings.TrimSpace(line)
			if body != "" && markdownIndent(line, 0) >= 4 ||
				markdownBlockEnd.MatchString(body) || markdownListPrefix.MatchString(body) ||
				strings.HasPrefix(body, ">") || strings.HasPrefix(body, "~~~") {
				return true
			}
		}
		return false
	}
	marker := func(list htmlList) string {
		if list.ordered {
			return fmt.Sprintf("%d. ", list.items)
		}
		return "- "
	}
	itemIndent := func() string {
		columns := 0
		for _, list := range lists {
			columns += len(marker(list))
		}
		return strings.Repeat(" ", columns)
	}
	for from < len(detail) {
		if exceeded || unsafeBoundary {
			return detail, false
		}
		// Visit one match at a time, without retaining every match in a
		// potentially large finding before the output budget is checked.
		m := htmlItemParts.FindStringSubmatchIndex(detail[from:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += from
			}
		}
		// Search for paired code closers only once per forward position,
		// including exhausted searches. Unmatched pre openers leave the
		// raw <pre> prefix and the following code tag for normal handling.
		if m[4] >= 0 {
			if close := preCloser.find(detail, m[1], "</code></pre>"); close >= 0 {
				m[5], m[1] = close, close+len("</code></pre>")
			} else {
				m[4], m[1] = -1, m[0]+len("<pre>")
			}
		} else if detail[m[0]:m[1]] == "<code>" {
			if close := inlineCloser.find(detail, m[1], "</code>"); close >= 0 {
				m[1] = close + len("</code>")
			}
		}
		// Bare inline content after a block inside an open item has no
		// supported continuation indentation. Preserve the original shape
		// rather than assigning it to the wrong list item.
		if blockEnded {
			part := strings.TrimSpace(detail[m[0]:m[1]])
			if strings.TrimSpace(detail[from:m[0]]) != "" ||
				(part != "<div>" && part != "</div>" && part != "<li>" && part != "</li>" &&
					part != "<ul>" && part != "</ul>" && part != "<ol>" && part != "</ol>" && m[4] < 0) {
				return detail, false
			}
			blockEnded = false
		}
		if ambiguousProse(detail[from:m[0]]) {
			return detail, false
		}
		writeProse(detail[from:m[0]])
		from = m[1]
		if exceeded {
			return detail, false
		}
		switch part := detail[m[0]:m[1]]; {
		case m[10] >= 0:
			// Plain lower-case wrapper tags matched the supported branch above.
			// An attributed or otherwise unsupported tag must not be
			// separated from its matching wrapper or item tags.
			return detail, false
		case part == "<pre>":
			write(part)
		case strings.HasPrefix(part, "```"):
			write(part)
		case m[4] >= 0:
			convertedMarkup = true
			language, body := "", strings.TrimSuffix(html.UnescapeString(detail[m[4]:m[5]]), "\n")
			if m[2] >= 0 {
				language = detail[m[2]:m[3]]
			}
			fence := codeDelimiter(body, 3)
			indent := ""
			if len(lists) > 0 && lists[len(lists)-1].itemStart >= 0 {
				indent = itemIndent()
			}
			if len(lists) == 0 || lists[len(lists)-1].itemStart != out.Len() {
				write("\n\n" + indent)
			}
			// Bound the indentation expansion before ReplaceAll allocates it.
			if len(body) > maxOutput || len(indent) > 0 && strings.Count(body, "\n") > (maxOutput-len(body))/len(indent) {
				return detail, false
			}
			write(fence + language + "\n" + indent)
			write(strings.ReplaceAll(body, "\n", "\n"+indent))
			write("\n" + indent + fence + "\n\n")
			blockEnded = indent != ""
		case strings.HasPrefix(part, "<code>") && strings.HasSuffix(part, "</code>"):
			convertedMarkup = true
			body := html.UnescapeString(part[len("<code>") : len(part)-len("</code>")])
			if body == "" {
				continue
			}
			// Decoded line endings can create Markdown block boundaries,
			// even when the HTML source had no physical line break.
			if strings.ContainsAny(body, "\r\n") {
				return detail, false
			}
			// Adjacent inline delimiters would become one Markdown run.
			// Retain the original HTML rather than inserting visible
			// whitespace or changing the code text.
			if (out.Len() > 0 && out.String()[out.Len()-1] == '`') ||
				(from < len(detail) && detail[from] == '`') || markdownEscaped(out.String(), out.Len()) {
				return detail, false
			}
			fence := codeDelimiter(body, 1)
			if strings.HasPrefix(body, "`") || strings.HasSuffix(body, "`") ||
				(strings.HasPrefix(body, " ") && strings.HasSuffix(body, " ") && strings.Trim(body, " ") != "") {
				body = " " + body + " "
			}
			write(fence + body + fence)
		case m[6] >= 0:
			convertedMarkup = true
			link := markdownHTMLLink(detail[m[8]:m[9]], detail[m[6]:m[7]])
			// A literal exclamation or unmatched backslash must not
			// turn the generated link into an image or escaped bracket.
			if strings.HasPrefix(link, "[") &&
				(strings.HasSuffix(out.String(), "!") || markdownEscaped(out.String(), out.Len())) {
				return detail, false
			}
			write(link)
		case part[0] == '&':
			decoded := html.UnescapeString(part)
			// Markdown resolves entities as literal text after recognizing
			// its syntax. Do not promote prose punctuation to tags, links,
			// comments, code, or block markers. Code bodies decode separately.
			if strings.ContainsAny(decoded, "\\`*_{}[]<>()#+-.!|&:~=\" \r\n\t") {
				write(part)
			} else {
				write(decoded)
			}
		default:
			part = strings.TrimSpace(part)
			switch tag := strings.Trim(part, "</>"); tag {
			case "ol", "ul":
				convertedMarkup = true
				// Unwrapping is limited to explicitly bounded list items.
				// Do not guess HTML's implicit-closing rules or list kind.
				if part[1] == '/' && len(lists) > 0 &&
					(lists[len(lists)-1].itemStart >= 0 || lists[len(lists)-1].ordered != (tag == "ol")) {
					return detail, false
				}
				if part[1] == '/' && len(lists) > 0 {
					lastClosedDepth, lastClosedAt, lastClosedOrdered = len(lists)-1, out.Len(), tag == "ol"
				}
				switch {
				case part[1] != '/':
					if lastClosedDepth == len(lists) && lastClosedOrdered == (tag == "ol") &&
						strings.TrimSpace(out.String()[lastClosedAt:]) == "" {
						return detail, false
					}
					if len(lists) == maxDepth {
						return detail, false
					}
					if lists = append(lists, htmlList{ordered: tag == "ol", itemStart: -1}); len(lists) > 1 {
						write("\n")
						continue
					}
				case len(lists) > 1:
					lists, innerEnd = lists[:len(lists)-1], m[1]
					blockEnded = lists[len(lists)-1].itemStart >= 0
					continue
				default:
					lists = nil
				}
				write("\n\n")
			case "li":
				switch {
				case len(lists) == 0:
					write("\n\n")
				case part[1] == '/':
					if lists[len(lists)-1].itemStart < 0 {
						return detail, false
					}
					lists[len(lists)-1].itemStart = -1
					if m[0] != innerEnd {
						write("\n")
					}
				default:
					if lists[len(lists)-1].itemStart >= 0 {
						return detail, false
					}
					for _, outer := range lists[:len(lists)-1] {
						write(strings.Repeat(" ", len(marker(outer))))
					}
					lists[len(lists)-1].items++
					write(marker(lists[len(lists)-1]))
					lists[len(lists)-1].itemStart = out.Len()
				}
			case "div":
				if part == "</div>" && len(lists) > 0 && lists[len(lists)-1].itemStart >= 0 {
					blockEnded = true
				}
				if part == "<div>" && len(lists) > 0 {
					item := &lists[len(lists)-1]
					if item.itemStart >= 0 {
						// The first paragraph starts at the marker; later
						// paragraphs continue under the item's content.
						if out.Len() != item.itemStart {
							write("\n\n")
							write(itemIndent())
						}
						continue
					}
				}
				write("\n\n")
			case "strong", "em":
				convertedMarkup = true
				// Literal delimiter punctuation in HTML text must not
				// become Markdown syntax or join the new emphasis run.
				delimiter, open := "**", &strongOpen
				if tag == "em" {
					delimiter, open = "_", &emOpen
				}
				if *open == (part[1] != '/') ||
					(out.Len() > 0 && out.String()[out.Len()-1] == delimiter[0]) ||
					(from < len(detail) && detail[from] == delimiter[0]) ||
					markdownEscaped(out.String(), out.Len()) {
					return detail, false
				}
				// Keep only conservative emphasis boundaries: no whitespace
				// immediately inside and no word characters immediately
				// outside the delimiters. Check the emitted text on both sides.
				opening := part[1] != '/'
				previous, _ := utf8.DecodeLastRuneInString(out.String())
				if opening && out.Len() > 0 && !outerBoundary(previous) ||
					!opening && (out.Len() == 0 || unicode.IsSpace(previous)) {
					return detail, false
				}
				*open = opening
				write(delimiter)
				if opening {
					pendingBoundary = afterEmphasisOpen
				} else {
					pendingBoundary = afterEmphasisClose
				}
			case "code":
				convertedMarkup = true
				// Complete supported pairs were consumed above. A
				// standalone closer may belong to an unsupported
				// attributed opener. Do not construct a mismatched
				// delimiter. Retain the established truncated-opener
				// handling for incomplete provider captures.
				if part == "</code>" ||
					(out.Len() > 0 && out.String()[out.Len()-1] == '`') ||
					(from < len(detail) && detail[from] == '`') ||
					markdownEscaped(out.String(), out.Len()) {
					return detail, false
				}
				write("`")
			default:
				// These wrappers emit blank lines, not a proved item
				// continuation. Never move their following content out
				// of the currently open list item.
				if (tag == "hr" || tag == "details" || tag == "summary") &&
					len(lists) > 0 && lists[len(lists)-1].itemStart >= 0 {
					return detail, false
				}
				if tag == "hr" {
					convertedMarkup = true
				}
				write("\n\n")
			}
		}
	}
	if blockEnded && strings.TrimSpace(detail[from:]) != "" || ambiguousProse(detail[from:]) {
		return detail, false
	}
	writeProse(detail[from:])
	if exceeded || unsafeBoundary || pendingBoundary == afterEmphasisOpen || strongOpen || emOpen ||
		unconvertedTag && convertedMarkup {
		return detail, false
	}
	return out.String(), true
}

// Escape the literal text and destination independently, after HTML decoding.
// Escaped ampersands prevent Markdown from decoding a second entity.
var linkTextEscaper = strings.NewReplacer(
	"\\", "\\\\", "[", "\\[", "]", "\\]", "`", "\\`",
	"*", "\\*", "_", "\\_", "<", "\\<", ">", "\\>", "&", "\\&", "!", "\\!",
)
var linkDestEscaper = strings.NewReplacer(
	"\\", "\\\\", "(", "\\(", ")", "\\)", "<", "\\<", ">", "\\>", "&", "\\&", " ", "%20",
)

func markdownHTMLLink(rawLabel, rawHref string) string {
	label := linkTextEscaper.Replace(strings.Join(strings.Fields(html.UnescapeString(rawLabel)), " "))
	href := html.UnescapeString(rawHref)
	u, err := url.Parse(href)
	// Do not create active links from malformed or unsupported schemes.
	if err != nil || (u.Scheme != "" && !strings.EqualFold(u.Scheme, "https") &&
		!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "mailto")) {
		return label + " (" + linkTextEscaper.Replace(strings.Join(strings.Fields(href), " ")) + ")"
	}
	return "[" + label + "](" + linkDestEscaper.Replace(u.String()) + ")"
}

// codeDelimiter chooses a fence longer than any run in body, in one scan.
func codeDelimiter(body string, minimum int) string {
	longest, run := 0, 0
	for i := 0; i < len(body); i++ {
		if body[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(minimum, longest+1))
}

func sameByteRun(s string, start int) int {
	end := start + 1
	for end < len(s) && s[end] == s[start] {
		end++
	}
	return end
}

// markdownFenceEnd recognizes a line-start backtick or tilde fence, including
// longer closing fences. An unclosed fence extends to the container end or EOF.
func markdownFenceEnd(s string, start, end, baseIndent, quoteDepth int) (int, bool) {
	if end-start < 3 {
		return 0, false
	}
	next := strings.IndexByte(s[end:], '\n')
	if next < 0 {
		if s[start] == '`' && strings.ContainsRune(s[end:], '`') {
			return 0, false
		}
		return len(s), true
	}
	if s[start] == '`' && strings.ContainsRune(s[end:end+next], '`') {
		return 0, false
	}
	for pos := end + next + 1; pos < len(s); {
		newline := strings.IndexByte(s[pos:], '\n')
		lineEnd := len(s)
		if newline >= 0 {
			lineEnd = pos + newline
		}
		line := s[pos:lineEnd]
		quoteBytes, depth := markdownQuotePrefix(line, quoteDepth)
		if depth < quoteDepth {
			// Fences cannot extend past the explicit quote container.
			return pos - 1, true
		}
		quoteColumn := markdownColumns(line[:quoteBytes])
		line = line[quoteBytes:]
		contentStart := pos + quoteBytes
		indent := contentStart + len(line) - len(strings.TrimLeft(line, " \t"))
		columns := advanceMarkdownColumns(quoteColumn, s[contentStart:indent]) - quoteColumn
		if baseIndent > 0 && columns < baseIndent && strings.Trim(line, " \t\r") != "" {
			// An outdented nonblank line has left this list container.
			return pos - 1, true
		}
		if columns >= baseIndent && columns <= baseIndent+3 && indent < lineEnd && s[indent] == s[start] {
			closeEnd := sameByteRun(s, indent)
			if closeEnd-indent >= end-start && strings.Trim(s[closeEnd:lineEnd], " \t\r") == "" {
				return lineEnd, true
			}
		}
		pos = lineEnd + 1
	}
	return len(s), true
}

// Consume quote markers, allowing up to three spaces before each and
// one optional space after it. A negative limit finds the opening depth;
// a nonnegative limit leaves any additional markers as fence contents.
func markdownQuotePrefix(line string, limit int) (int, int) {
	from, depth := 0, 0
	for limit < 0 || depth < limit {
		pos := from
		for pos < len(line) && pos-from < 3 && line[pos] == ' ' {
			pos++
		}
		if pos == len(line) || line[pos] != '>' {
			break
		}
		from = pos + 1
		if from < len(line) && (line[from] == ' ' || line[from] == '\t') {
			from++
		}
		depth++
	}
	return from, depth
}

var markdownListPrefix = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])(?:[ \t]+|\r?$)`)

// A thematic break takes precedence over list markers in its container.
// Find the only possible break suffix once per line, so deeply nested
// marker prefixes cannot make the scanners repeatedly inspect the suffix.
func markdownThematicBreakStart(line string) int {
	line = strings.TrimRight(line, " \t\r")
	if line == "" {
		return -1
	}
	marker := line[len(line)-1]
	if marker != '*' && marker != '-' && marker != '_' {
		return -1
	}
	start, count := -1, 0
	for i := len(line) - 1; i >= 0; i-- {
		switch line[i] {
		case marker:
			start, count = i, count+1
		case ' ', '\t':
		default:
			if count >= 3 {
				return start
			}
			return -1
		}
	}
	if count >= 3 {
		return start
	}
	return -1
}

// An empty item has one implicit padding column, regardless of trailing
// whitespace. Both scanners use the same continuation/content columns.
func markdownListMarker(line string, indent, quoteColumn int) (marker string, contentIndent, continuationIndent int, empty bool) {
	marker = strings.TrimSuffix(markdownListPrefix.FindString(line), "\r")
	if marker == "" {
		return
	}
	// The marker regexp already consumes its padding. Checking only
	// the leading remainder avoids rescanning a long trailing pad for
	// each nested marker on the line.
	empty = strings.TrimLeft(line[len(marker):], " \t\r") == ""
	width := indent + len(strings.TrimRight(marker, " \t"))
	contentIndent = advanceMarkdownColumns(quoteColumn+indent, marker) - quoteColumn
	continuationIndent = contentIndent
	if empty {
		contentIndent = width + 1
		continuationIndent = contentIndent
	} else if contentIndent-width >= 5 {
		continuationIndent = width + 1
	}
	return
}

func markdownColumns(prefix string) int {
	return advanceMarkdownColumns(0, prefix)
}

func advanceMarkdownColumns(columns int, prefix string) int {
	for _, ch := range prefix {
		if ch == '\t' {
			columns += 4 - columns%4
		} else {
			columns++
		}
	}
	return columns
}

func markdownIndent(line string, quoteColumn int) int {
	return advanceMarkdownColumns(quoteColumn, line[:len(line)-len(strings.TrimLeft(line, " \t"))]) - quoteColumn
}

// Empty items and ordered lists starting at a number other than one
// cannot interrupt the paragraph of the current container.
func markdownListInterruptsParagraph(marker string, empty bool) bool {
	if empty {
		return false
	}
	if marker[0] >= '0' && marker[0] <= '9' {
		digits := strings.TrimRight(strings.TrimRight(marker, " \t"), ".)")
		return strings.TrimLeft(digits, "0") == "1"
	}
	return true
}

// List identity is deliberately limited to the already recognized marker,
// its starting column and the continuation column. Both scans retain this
// information so explicit same-kind siblings can be distinguished from
// uncertain lazy continuations without extending the supported grammar.
type markdownListContainer struct {
	start, continuation int
	kind                byte
}

func markdownMarkerKind(marker string) byte {
	trimmed := strings.TrimRight(marker, " \t")
	return trimmed[len(trimmed)-1]
}

// An outdent can be a lazy continuation, not a new container. If
// dropping paragraph state would permit a non-interrupting marker to
// start a block, accept only an explicit sibling of a known container
// at the same quote depth, marker column and marker kind.
func ambiguousContainerExit(paragraph bool, previousQuote, quote, listIndent, indent int, body string, lists []markdownListContainer) bool {
	if !paragraph || !(quote < previousQuote || quote == previousQuote && indent < listIndent) {
		return false
	}
	marker, _, _, empty := markdownListMarker(strings.TrimLeft(body, " \t"), indent, 0)
	if marker == "" || markdownListInterruptsParagraph(marker, empty) {
		return false
	}
	if quote == previousQuote {
		kind := markdownMarkerKind(marker)
		// Only containers that the existing outdent logic would leave
		// could have this marker as a sibling.
		for i := len(lists) - 1; i >= 0 && indent < lists[i].continuation; i-- {
			if lists[i].start == indent && lists[i].kind == kind {
				return false
			}
		}
	}
	return true
}

// An indented example cannot interrupt a paragraph. Headings and thematic
// breaks end their own blocks even without a following blank line.
var markdownBlockEnd = regexp.MustCompile(`^(?:#{1,6}(?:[ \t].*)?|=+|-+|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,}|(?:-[ \t]*){3,})$`)

// The first line has already been checked, including any list marker.
// Measure subsequent lines inside the same quote and list. Preserve blank
// lines within the example but leave trailing ones for whitespace cleanup.
func indentedCodeEnd(s string, firstEnd, required, quoteDepth int) int {
	end := firstEnd
	for pos := firstEnd + 1; pos < len(s); {
		line, _, _ := strings.Cut(s[pos:], "\n")
		prefix, depth := markdownQuotePrefix(line, quoteDepth)
		if depth != quoteDepth {
			break
		}
		body := line[prefix:]
		if strings.Trim(body, " \t\r") != "" {
			if markdownIndent(body, markdownColumns(line[:prefix])) < required {
				break
			}
			end = pos + len(line)
		}
		pos += len(line) + 1
	}
	if end > 0 && s[end-1] == '\r' {
		end--
	}
	return end
}

// markdownEscaped reports whether Markdown escapes the character at pos.
func markdownEscaped(s string, pos int) bool {
	slashes := 0
	for j := pos - 1; j >= 0 && s[j] == '\\'; j-- {
		slashes++
	}
	return slashes%2 != 0
}

// A scanner visits opening delimiters in increasing source order. Retain
// the nearest closing marker (including an exhausted search) so malformed
// input cannot repeatedly scan the same suffix for an unmatched opener.
type htmlCloser struct {
	searched bool
	next     int
	escaped  bool
}

func (c *htmlCloser) find(s string, from int, marker string) int {
	if c.searched && (c.next < 0 || c.next >= from) {
		return c.next
	}
	c.searched = true
	c.next = strings.Index(s[from:], marker)
	if c.next >= 0 {
		c.next += from
		c.escaped = markdownEscaped(s, c.next)
	}
	return c.next
}

type htmlDelimiters struct {
	inlineCode, preCode, comment, prompt, picture htmlCloser
}

func (d *htmlDelimiters) quotedCodeEnd(s string, start int) int {
	if strings.HasPrefix(s[start:], "<code>") {
		const closer = "</code>"
		if close := d.inlineCode.find(s, start+len("<code>"), closer); close >= 0 {
			return close + len(closer)
		}
	} else if strings.HasPrefix(s[start:], "<pre><code") {
		if match := htmlPreCodeStart.FindStringIndex(s[start:]); match != nil {
			const closer = "</code></pre>"
			if close := d.preCode.find(s, start+match[1], closer); close >= 0 {
				return close + len(closer)
			}
		}
	}
	return start
}

// Do not skip past an escaped closing marker: the protection pass must
// reach it before the decoration regexes run. An escaped prompt opener is
// only a literal comment. An unclosed prompt is also an ordinary comment.
func (d *htmlDelimiters) decorationEnd(s string, start int, escaped bool) int {
	const promptStart, promptEnd = "<!-- ai-agent-prompt:start -->", "<!-- ai-agent-prompt:end -->"
	switch {
	case strings.HasPrefix(s[start:], "<!--"):
		if !escaped && strings.HasPrefix(s[start:], promptStart) {
			if close := d.prompt.find(s, start+len(promptStart), promptEnd); close >= 0 {
				if d.prompt.escaped {
					return start + len(promptStart)
				}
				return close + len(promptEnd)
			}
		}
		const closer = "-->"
		if close := d.comment.find(s, start+len("<!--"), closer); close >= 0 {
			return close + len(closer)
		}
	case strings.HasPrefix(s[start:], "<picture>"):
		const closer = "</picture>"
		if close := d.picture.find(s, start+len("<picture>"), closer); close >= 0 {
			if !escaped && d.picture.escaped {
				return start
			}
			return close + len(closer)
		}
	case escaped && strings.HasPrefix(s[start:], "</picture>"):
		return start + len("</picture>")
	}
	return start
}

// Locate the first content line after complete leading presentation
// decoration. Keep its indentation; an indented literal comment is not
// decoration. Both protection scans use the same body classification.
func leadingPresentationBody(s string) string {
	var delimiters htmlDelimiters
	for pos := 0; pos < len(s); {
		start := len(s) - len(strings.TrimLeftFunc(s[pos:], unicode.IsSpace))
		lineStart := pos
		if last := strings.LastIndexByte(s[pos:start], '\n'); last >= 0 {
			lineStart = pos + last + 1
		}
		if start == len(s) {
			return ""
		}
		if markdownIndent(s[lineStart:start], 0) >= 4 {
			return s[lineStart:]
		}
		end := delimiters.decorationEnd(s, start, false)
		if end == start {
			return s[lineStart:]
		}
		pos = end
	}
	return ""
}

func rawHTMLItem(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(leadingPresentationBody(s)), "<li><div>")
}

func leadingIndentedList(s string) bool {
	line, _, _ := strings.Cut(leadingPresentationBody(s), "\n")
	body := strings.TrimLeft(line, " \t")
	return len(body) < len(line) && markdownListPrefix.MatchString(body)
}

func trimCompactDetail(s string, keepIndent bool) string {
	if !keepIndent {
		return strings.TrimSpace(s)
	}
	for {
		line, rest, hasLine := strings.Cut(s, "\n")
		if !hasLine || strings.TrimSpace(line) != "" {
			break
		}
		s = rest
	}
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

// Inline code may span physical lines within a paragraph, but not blank
// lines or interrupting Markdown block markers. Index equal runs within
// those boundaries once rather than searching from each unmatched run.
func markdownInlineRuns(s string) (map[int]int, bool) {
	if !strings.ContainsRune(s, '`') {
		return nil, true
	}
	next := map[int]int{}
	type runPosition struct{ offset, block int }
	last := map[int]runPosition{}
	block, paragraph := 0, false
	breakBlock := func() {
		block++
		paragraph = false
	}
	var listIndents []markdownListContainer
	listIndent, explicitQuote := 0, 0
	var commentCloser htmlCloser
	commentEnd, commentLineEnd := -1, -1
	standaloneComment := false
	rawItem := rawHTMLItem(s)
	for pos := 0; pos < len(s); {
		line, _, _ := strings.Cut(s[pos:], "\n")
		lineEnd := pos + len(line)
		quoteBytes, depth := markdownQuotePrefix(line, -1)
		// A new explicit quote interrupts a paragraph. An unmarked
		// ordinary continuation can still belong to the existing quote.
		if depth > explicitQuote {
			breakBlock()
			listIndents = listIndents[:0]
			listIndent = 0
			explicitQuote = depth
		}
		quoteColumn := markdownColumns(line[:quoteBytes])
		body := line[quoteBytes:]
		indent := markdownIndent(body, quoteColumn)
		content := len(body) - len(strings.TrimLeft(body, " \t"))
		if !rawItem && ambiguousContainerExit(paragraph, explicitQuote, depth, listIndent, indent, body, listIndents) {
			return nil, false
		}
		if !rawItem {
			if strings.Trim(body, " \t\r") != "" {
				for len(listIndents) > 0 && indent < listIndents[len(listIndents)-1].continuation {
					listIndents = listIndents[:len(listIndents)-1]
					paragraph = false
				}
				listIndent = 0
				if len(listIndents) > 0 {
					listIndent = listIndents[len(listIndents)-1].continuation
				}
			}
			// Use the same marker/indent convention as the protection pass.
			// A new item is a new block, not a paragraph continuation.
			for thematic := markdownThematicBreakStart(body); indent <= listIndent+3 && content != thematic; {
				marker, nextIndent, continuation, empty := markdownListMarker(body[content:], indent, quoteColumn)
				if marker == "" || paragraph && !markdownListInterruptsParagraph(marker, empty) {
					break
				}
				breakBlock()
				explicitQuote = depth
				content += len(marker)
				listIndents = append(listIndents, markdownListContainer{start: indent, continuation: continuation, kind: markdownMarkerKind(marker)})
				indent, listIndent = nextIndent, continuation
			}
		}
		body = strings.TrimRight(body[content:], " \t\r")
		// Use the same fence boundary as the protection pass. Do not
		// index literal ticks, comments or block markers inside code,
		// or pair an inline run across a fenced block.
		if !rawItem && indent >= listIndent && indent <= listIndent+3 && body != "" &&
			(body[0] == '`' || body[0] == '~') {
			start := pos + quoteBytes + content
			if end, fenced := markdownFenceEnd(s, start, start+sameByteRun(body, 0), listIndent, depth); fenced {
				breakBlock()
				explicitQuote = 0
				pos = end + 1
				continue
			}
		}
		// The inline-run index does not parse HTML block contents. In a
		// mixed layout, a tick inside a block-start pre/code element must
		// not pair with surrounding Markdown. Retain the original rather
		// than assigning either role to a run in this unsupported layout.
		// The separately supported HTML-item converter is unchanged.
		if !rawItem && indent >= listIndent && indent <= listIndent+3 && htmlPreCodeStart.MatchString(body) {
			return nil, false
		}
		if !rawItem && indent >= listIndent && indent <= listIndent+3 && strings.HasPrefix(body, "<!--") {
			start := pos + quoteBytes + content + len("<!--")
			if close := commentCloser.find(s, start, "-->"); close >= 0 {
				if close != commentEnd {
					commentEnd = close
					end := close + len("-->")
					tail, _, _ := strings.Cut(s[end:], "\n")
					commentLineEnd = end + len(tail)
					standaloneComment = strings.Trim(tail, " \t\r") == ""
				}
				// A standalone comment interrupts the paragraph. Do not
				// index its backticks or pair spans across that boundary.
				// A closing line with following content may instead be a
				// literal example inside multiline inline code; retain
				// the existing handling of those supported examples.
				if standaloneComment {
					breakBlock()
					explicitQuote = 0
					pos = commentLineEnd + 1
					continue
				}
			}
		}
		singleBlock := body == ""
		if indent >= listIndent && indent <= listIndent+3 && body != "" {
			singleBlock = markdownBlockEnd.MatchString(body)
			if body[0] == '`' || body[0] == '~' {
				runEnd := sameByteRun(body, 0)
				// A real fence can interrupt prose. A same-line
				// backtick span is not a fence opener.
				singleBlock = singleBlock || runEnd >= 3 &&
					(body[0] == '~' || !strings.ContainsRune(body[runEnd:], '`'))
			}
		}
		if singleBlock {
			breakBlock()
		}
		for i := pos; i < lineEnd; {
			if s[i] != '`' {
				i++
				continue
			}
			// Keep the full run as a potential closer: backslash
			// escapes do not apply inside an existing code span.
			// The protection pass refuses ambiguous escaped openers
			// that it reaches outside protected spans.
			end := sameByteRun(s, i)
			if previous, ok := last[end-i]; ok && previous.block == block {
				next[previous.offset] = i
			}
			last[end-i] = runPosition{i, block}
			i = end
		}
		if singleBlock {
			breakBlock()
			explicitQuote = 0
		} else {
			paragraph = true
		}
		pos = lineEnd + 1
	}
	return next, true
}

// quotedCodePrefix picks a marker absent from the source without building
// progressively longer candidates. If the base appears N times, at least
// one of N+1 distinct fixed-width suffixes is absent. Index the occupying
// occurrences in a second linear scan; the chosen prefix stays short even
// when the source contains a very long run of underscores.
func quotedCodePrefix(s string) string {
	const base = "\x00fc-quoted-code:"
	count := strings.Count(s, base)
	if count == 0 {
		return base
	}
	width := len(strconv.Itoa(count))
	used := make([]bool, count+1)
	for {
		offset := strings.Index(s, base)
		if offset < 0 {
			break
		}
		s = s[offset+len(base):]
		if len(s) < width+2 || s[0] != '_' || s[width+1] != ':' {
			continue
		}
		if candidate, err := strconv.Atoi(s[1 : width+1]); err == nil && candidate >= 0 && candidate <= count {
			used[candidate] = true
		}
	}
	missing := 0
	for missing < count && used[missing] {
		missing++
	}
	return fmt.Sprintf("%s_%0*d:", base, width, missing)
}

// protectQuotedCode hides quoted Markdown and supported HTML code from the
// presentation-only regexes. Separate HTML replacements let the list-item
// converter still render its own code elements after decorations are removed.
type quotedCodeRestore struct {
	prefix                   string
	markdown, html           *strings.Replacer
	markdownCount, htmlCount int
	inlineMarkers            map[string]bool
}

func (r quotedCodeRestore) intact(s string, count int) bool {
	return strings.Count(s, r.prefix) == count
}

// joinedMarkers detects delimiter-boundary changes caused by removing decoration
// or converting HTML next to a protected Markdown span. Marker text is uniquely
// reserved and intactness is checked separately. Scan each marker once.
func (r quotedCodeRestore) joinedMarkers(s string) bool {
	if len(r.inlineMarkers) == 0 {
		return false
	}
	previousInlineEnd := -1
	for from := 0; from < len(s); {
		pos := strings.Index(s[from:], r.prefix)
		if pos < 0 {
			break
		}
		start := from + pos
		end := start + len(r.prefix)
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			end++
		}
		if end >= len(s) || s[end] != ';' {
			return true
		}
		end++
		if r.inlineMarkers[s[start:end]] {
			if previousInlineEnd == start || (start > 0 && s[start-1] == '`') ||
				markdownEscaped(s, start) || (end < len(s) && s[end] == '`') {
				return true
			}
			previousInlineEnd = end
		}
		from = end
	}
	return false
}

// An angle-delimited construct with a backtick or an HTML tag with
// decoration-like text in a quoted attribute is ambiguous for the presentation
// scanners. Retain the original instead of interpreting it as code or
// decoration. This forward-only scan does not validate links or HTML.
var inlineHTMLAttributeStart = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9-]*[\s]|<[A-Za-z][A-Za-z0-9+.-]*:`)

func literalDecorationAt(s string) bool {
	return strings.HasPrefix(s, "<!--") || strings.HasPrefix(s, "<picture>")
}

func hasLiteralMarkupRisk(s string) bool {
	return strings.ContainsRune(s, '`') || strings.Contains(s, "<!--") || strings.Contains(s, "<picture>")
}

func ambiguousHTMLAttribute(s string) bool {
	if !hasLiteralMarkupRisk(s) {
		return false
	}
	for from := 0; from < len(s); {
		match := inlineHTMLAttributeStart.FindStringIndex(s[from:])
		if match == nil {
			break
		}
		angleURI := s[from+match[1]-1] == ':'
		from += match[1]
		var quote byte
	attributes:
		for from < len(s) {
			c := s[from]
			if c == '`' || (quote != 0 || angleURI) && literalDecorationAt(s[from:]) {
				return true
			}
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else {
				switch c {
				case '"', '\'':
					quote = c
				case '>':
					from++
					break attributes
				case '<':
					// A new candidate begins at this position.
					break attributes
				}
			}
			from++
		}
	}
	return false
}

// Link destinations and titles can contain literal markup. Neither the
// inline-run index nor decoration cleanup parses their grammar.
func ambiguousLinkTarget(s string) bool {
	if !hasLiteralMarkupRisk(s) {
		return false
	}
	// Reference definitions may span several lines and their titles need
	// not be followed by a blank line. Decline this mixed layout rather
	// than guessing where a potential reference definition ends.
	if strings.Contains(s, "]:") {
		return true
	}
	for from := 0; from < len(s); {
		start := strings.Index(s[from:], "](")
		if start < 0 {
			return false
		}
		from += start + 2
		depth := 1
		var quote byte
		for from < len(s) && depth > 0 {
			c := s[from]
			if c == '`' || literalDecorationAt(s[from:]) {
				return true
			}
			if c == '\\' && from+1 < len(s) {
				// An escaped tick is still ambiguous for the run index.
				if s[from+1] == '`' {
					return true
				}
				from += 2
				continue
			}
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else {
				switch c {
				case '"', '\'':
					if from > 0 && (s[from-1] == ' ' || s[from-1] == '\t' || s[from-1] == '\n') {
						quote = c
					}
				case '(':
					depth++
				case ')':
					depth--
				}
			}
			from++
		}
	}
	return false
}

var quotedHTMLTag = regexp.MustCompile(`(?i)<(?:pre|code|textarea|script|style)[\s/>]`)

// Keep established no-cleanup handling of incomplete quoted markup. If
// decoration or blank-line cleanup could change literal contents, admit
// only the complete shapes the protection pass already understands.
func unsupportedQuotedHTML(s string) bool {
	if !strings.Contains(strings.TrimSpace(s), "\n\n\n") && !strings.Contains(s, "<!--") && !strings.Contains(s, "<picture>") {
		return false
	}
	var delimiters htmlDelimiters
	for from := 0; from < len(s); {
		match := quotedHTMLTag.FindStringIndex(s[from:])
		if match == nil {
			return false
		}
		start := from + match[0]
		end := delimiters.quotedCodeEnd(s, start)
		if end == start {
			return true
		}
		from = end
	}
	return false
}

func protectQuotedCode(s string) (string, quotedCodeRestore, bool) {
	if ambiguousHTMLAttribute(s) || ambiguousLinkTarget(s) || unsupportedQuotedHTML(s) {
		return s, quotedCodeRestore{}, false
	}
	// The protection scanners operate on LF/CRLF lines. A bare CR may
	// separate Markdown blocks too; preserve the original rather than
	// remove an example whose boundaries we cannot recognize.
	for rest := s; ; {
		pos := strings.IndexByte(rest, '\r')
		if pos < 0 {
			break
		}
		if pos+1 == len(rest) || rest[pos+1] != '\n' {
			return s, quotedCodeRestore{}, false
		}
		rest = rest[pos+2:]
	}
	// A tab after a quote marker can contribute more than the one column
	// the marker consumes. The quote-first scanners cannot represent the
	// remaining columns reliably. Check the physical lines before any
	// span can hide an unsupported quote prefix.
	if strings.Contains(s, ">\t") {
		for rest := s; rest != ""; {
			line, next, _ := strings.Cut(rest, "\n")
			prefix, _ := markdownQuotePrefix(line, -1)
			if strings.Contains(line[:prefix], ">\t") {
				return s, quotedCodeRestore{}, false
			}
			rest = next
		}
	}
	// HTML conversion may decode a literal lookalike into a marker. Reserve
	// against both representations before hiding any quoted spans.
	prefixSource := s
	if rawHTMLItem(s) && strings.ContainsRune(s, '&') {
		if decoded := html.UnescapeString(s); decoded != s {
			prefixSource += "\n" + decoded
		}
	}
	prefix := quotedCodePrefix(prefixSource)
	var markdown, htmlCode []string
	var inlineMarkers map[string]bool
	var out strings.Builder
	nextRun, ok := markdownInlineRuns(s)
	if !ok {
		return s, quotedCodeRestore{}, false
	}
	from, listIndent := 0, 0
	var listIndents []markdownListContainer
	paragraph := false
	lineClosedList, commentClosedList := false, false
	fenceStart, fenceBase, quoteDepth := -1, 0, 0
	rawItem := rawHTMLItem(s)
	var delimiters htmlDelimiters
	for i := 0; i < len(s); {
		end := i
		inline := false
		replacements := &markdown
		// HTML wrappers use indentation for layout. In a Markdown list,
		// code needs four columns beyond the item's continuation indent.
		if i == 0 || s[i-1] == '\n' {
			lineClosedList = false
			line, _, _ := strings.Cut(s[i:], "\n")
			quoteBytes, depth := markdownQuotePrefix(line, -1)
			// Quote containers nested in a preceding list item are not
			// represented by our quote-first/list-second scanner. Check
			// before discarding the previous list state on a depth change.
			if !rawItem && depth > quoteDepth && len(listIndents) > 0 {
				outerBytes, _ := markdownQuotePrefix(line, quoteDepth)
				outerColumn := markdownColumns(line[:outerBytes])
				if markdownIndent(line[outerBytes:], outerColumn) >= listIndent {
					return s, quotedCodeRestore{}, false
				}
			}
			if !rawItem && ambiguousContainerExit(paragraph, quoteDepth, depth, listIndent,
				markdownIndent(line[quoteBytes:], markdownColumns(line[:quoteBytes])), line[quoteBytes:], listIndents) {
				return s, quotedCodeRestore{}, false
			}
			if depth != quoteDepth {
				listIndent, paragraph = 0, false
				listIndents = listIndents[:0]
			}
			quoteDepth = depth
			quoteColumn := markdownColumns(line[:quoteBytes])
			line = line[quoteBytes:]
			indent := markdownIndent(line, quoteColumn)
			content := len(line) - len(strings.TrimLeft(line, " \t"))
			if !rawItem {
				// Nonblank outdents close only the list containers they leave.
				// A marker may start up to three columns beyond its parent.
				if strings.Trim(line, " \t\r") != "" {
					for len(listIndents) > 0 && indent < listIndents[len(listIndents)-1].continuation {
						listIndents = listIndents[:len(listIndents)-1]
						lineClosedList = true
						paragraph = false
					}
					listIndent = 0
					if len(listIndents) > 0 {
						listIndent = listIndents[len(listIndents)-1].continuation
					}
				}
				for thematic := markdownThematicBreakStart(line); indent <= listIndent+3 && content != thematic; {
					marker, nextIndent, continuation, empty := markdownListMarker(line[content:], indent, quoteColumn)
					if marker == "" || paragraph && !markdownListInterruptsParagraph(marker, empty) {
						break
					}
					paragraph = false
					content += len(marker)
					listIndents = append(listIndents, markdownListContainer{start: indent, continuation: continuation, kind: markdownMarkerKind(marker)})
					indent, listIndent = nextIndent, continuation
				}
				body := strings.TrimRight(line[content:], " \t\r")
				// A quote introduced after a list marker (or its
				// continuation) needs alternating container parsing.
				// Do not compact this unsupported layout.
				if len(listIndents) > 0 && indent >= listIndent && indent <= listIndent+3 &&
					strings.HasPrefix(body, ">") {
					return s, quotedCodeRestore{}, false
				}
				if !paragraph && body != "" && indent >= listIndent+4 {
					// Removing the standalone outdenting comment would
					// leave this code's list membership unproved.
					if commentClosedList {
						return s, quotedCodeRestore{}, false
					}
					end = indentedCodeEnd(s, i+quoteBytes+len(line), listIndent+4, quoteDepth)
				}
				if body != "" && !strings.HasPrefix(body, "<!--") {
					commentClosedList = false
				}
				paragraph = end == i && body != "" && !markdownBlockEnd.MatchString(body)
			}
			fenceStart, fenceBase = -1, listIndent
			if indent >= listIndent && indent <= listIndent+3 {
				fenceStart = i + quoteBytes + content
			}
		}
		switch s[i] {
		case '<':
			if markdownEscaped(s, i) {
				if escaped := delimiters.decorationEnd(s, i, true); escaped != i {
					end = escaped
					break
				}
			}
			if quoted := delimiters.quotedCodeEnd(s, i); quoted != i {
				// A supported pre/code block starting at the container's
				// block boundary ends its paragraph. Preserve the following
				// indented example as code, even without a blank separator.
				// Inline code and the raw HTML-item converter keep their
				// existing paragraph handling.
				if !rawItem && i == fenceStart && strings.HasPrefix(s[i:], "<pre><code") {
					paragraph = false
				}
				end, replacements = quoted, &htmlCode
			} else if decoration := delimiters.decorationEnd(s, i, false); decoration != i {
				// Leave actual provider decoration intact for later removal.
				// A standalone comment at the current container's
				// block start ends the paragraph. Keep subsequent
				// indented examples eligible for code protection.
				if !rawItem && i == fenceStart && strings.HasPrefix(s[i:], "<!--") {
					remainder, following, hasLine := strings.Cut(s[decoration:], "\n")
					if strings.Trim(remainder, " \t\r") == "" {
						paragraph = false
						commentClosedList = commentClosedList || lineClosedList
					} else if hasLine {
						// Text on the closing line belongs to the HTML
						// block. Removing the comment could turn that
						// text into a paragraph and hide the next code
						// line. Keep the original in that ambiguous case.
						nextLine, _, _ := strings.Cut(following, "\n")
						prefix, depth := markdownQuotePrefix(nextLine, quoteDepth)
						body := nextLine[prefix:]
						if depth == quoteDepth && strings.Trim(body, " \t\r") != "" &&
							markdownIndent(body, markdownColumns(nextLine[:prefix])) >= listIndent+4 {
							return s, quotedCodeRestore{}, false
						}
					}
				}
				i = decoration
				continue
			}
		case '`', '~':
			runEnd := sameByteRun(s, i)
			// At an unprotected run, an escaped initial backtick
			// may leave the remaining ticks as a different opener.
			// The full-run index cannot safely resolve both roles.
			// Existing code spans have already consumed their
			// closers, so retain the original only in this case.
			if s[i] == '`' && runEnd-i > 1 && markdownEscaped(s, i) {
				return s, quotedCodeRestore{}, false
			}
			fenceEnd, isFence := 0, false
			if i == fenceStart {
				fenceEnd, isFence = markdownFenceEnd(s, i, runEnd, fenceBase, quoteDepth)
			}
			if isFence {
				paragraph = false
				end = fenceEnd
				// Preserve the opening indentation as well as the quoted body.
				for i > from && s[i-1] == ' ' {
					i--
				}
			} else if s[i] == '`' {
				if close, ok := nextRun[i]; ok && !markdownEscaped(s, i) {
					end = close + runEnd - i
					inline = true
				}
			}
			if end == i {
				i = runEnd
				continue
			}
		}
		if end == i {
			i++
			continue
		}
		out.WriteString(s[from:i])
		marker := fmt.Sprintf("%s%d;", prefix, len(markdown)+len(htmlCode))
		out.WriteString(marker)
		if inline {
			if inlineMarkers == nil {
				inlineMarkers = make(map[string]bool)
			}
			inlineMarkers[marker] = true
		}
		*replacements = append(*replacements, marker, s[i:end])
		from, i = end, end
	}
	out.WriteString(s[from:])
	return out.String(), quotedCodeRestore{
		prefix: prefix, markdown: strings.NewReplacer(markdown...), html: strings.NewReplacer(htmlCode...),
		markdownCount: len(markdown) / 2, htmlCount: len(htmlCode) / 2, inlineMarkers: inlineMarkers,
	}, true
}

// delimiterEligibility captures whether an adjacent emphasis run can open
// or close, without trying to pair runs or interpret the rest of the prose.
// A change in either role is an unproved presentation boundary.
type delimiterEligibility struct {
	open, close bool
}

func emphasisEligibility(marker byte, before, after rune) delimiterEligibility {
	beforeSpace, afterSpace := unicode.IsSpace(before), unicode.IsSpace(after)
	beforePunct := unicode.IsPunct(before) || unicode.IsSymbol(before)
	afterPunct := unicode.IsPunct(after) || unicode.IsSymbol(after)
	left := !afterSpace && (!afterPunct || beforeSpace || beforePunct)
	right := !beforeSpace && (!beforePunct || afterSpace || afterPunct)
	if marker == '_' {
		return delimiterEligibility{left && (!right || beforePunct), right && (!left || afterPunct)}
	}
	return delimiterEligibility{left, right}
}

// Cleanup runs several decoration passes. A deletion must not synthesize
// a delimiter that a later pass could interpret as an original decoration.
// Check every split of the fixed tokens, without rescanning surrounding prose.
func joinsDecorationToken(left, right string) bool {
	for _, token := range [...]string{"<!--", "-->", "<picture>", "</picture>"} {
		for split := 1; split < len(token); split++ {
			if strings.HasSuffix(left, token[:split]) && strings.HasPrefix(right, token[split:]) {
				return true
			}
		}
	}
	return false
}

// Entity references and angle-delimited scheme openers have bounded
// lexical prefixes. Refuse a possible newly formed token spanning a
// deletion without decoding entities or interpreting a URI.
var joinedLiteralToken = regexp.MustCompile(`^(?:&[A-Za-z0-9#]{1,32};|<[A-Za-z][A-Za-z0-9+.-]{0,31}:)`)

func joinsLiteralToken(left, right string) bool {
	const maxToken = 34
	left = left[max(0, len(left)-maxToken):]
	start := strings.LastIndexAny(left, "&<")
	if start < 0 {
		return false
	}
	left = left[start:]
	right = right[:min(len(right), maxToken)]
	match := joinedLiteralToken.FindStringIndex(left + right)
	return match != nil && match[1] > len(left)
}

// An absent neighboring rune is a whitespace boundary. Refuse deletion
// when it joins runs or changes the opening/closing eligibility of either
// surviving emphasis run. Protected code bypasses this presentation check.
func stableDecorationBoundary(left, right string, removedFirst, removedLast rune) bool {
	if joinsDecorationToken(left, right) || joinsLiteralToken(left, right) {
		return false
	}
	before, after := '\n', '\n'
	if left != "" {
		before, _ = utf8.DecodeLastRuneInString(left)
	}
	if right != "" {
		after, _ = utf8.DecodeRuneInString(right)
	}
	if before == after && (before == '*' || before == '_' || before == '`') {
		return false
	}
	// Joining a closing text bracket to a parenthesis, bracket or colon
	// can turn ordinary visible prose into Markdown syntax.
	// Preserve the original boundary without interpreting either text.
	if before == ']' && (after == '(' || after == '[' || after == ':') || before == '!' && after == '[' {
		return false
	}
	if before == '*' || before == '_' {
		pos := len(left) - 1
		for pos > 0 && left[pos-1] == byte(before) {
			pos--
		}
		neighbor := '\n'
		if pos > 0 {
			neighbor, _ = utf8.DecodeLastRuneInString(left[:pos])
		}
		if emphasisEligibility(byte(before), neighbor, removedFirst) != emphasisEligibility(byte(before), neighbor, after) {
			return false
		}
	}
	if after == '*' || after == '_' {
		pos := sameByteRun(right, 0)
		neighbor := '\n'
		if pos < len(right) {
			neighbor, _ = utf8.DecodeRuneInString(right[pos:])
		}
		if emphasisEligibility(byte(after), removedLast, neighbor) != emphasisEligibility(byte(after), before, neighbor) {
			return false
		}
	}
	return true
}

// Check whether a deletion can introduce a block at the affected line
// prefix. This is a conservative admission check, not block parsing.
// Bound the prefix work even on long lines with repeated decorations.
const blockPunctuation = " \t-*_=~`"

func createsBlockBoundary(leftLine, right string, removedFirst rune, punctuationOnly bool) bool {
	const maxPrefix = 128
	if len(leftLine) > maxPrefix {
		// Long runs of Markdown punctuation can still be thematic breaks
		// or fences; decline them rather than infer a block from a sample.
		return punctuationOnly
	}
	right = right[:min(len(right), maxPrefix-len(leftLine))]
	right, _, _ = strings.Cut(right, "\n")
	block := func(line string) bool {
		body := strings.TrimSpace(line)
		return body != "" && markdownIndent(line, 0) >= 4 ||
			markdownBlockEnd.MatchString(body) || markdownListPrefix.MatchString(body) ||
			strings.HasPrefix(body, ">") || strings.HasPrefix(body, "~~~") || strings.HasPrefix(body, "```")
	}
	return block(leftLine+right) && !block(leftLine+string(removedFirst))
}

// stripPresentationDecoration checks the grammar boundary of each removal
// instead of guessing how changed emphasis markers will render. Scan each
// consumed match once, retaining only the existing picture prefix.
func stripPresentationDecoration(s string, pattern *regexp.Regexp, replacement string) (string, bool) {
	var out strings.Builder
	lineStart := 0
	punctuationOnly := true
	afterRemoval := false
	var removedFirst, removedLast rune
	write := func(text string) bool {
		if text == "" {
			return true
		}
		if afterRemoval && (!stableDecorationBoundary(out.String(), text, removedFirst, removedLast) ||
			createsBlockBoundary(out.String()[lineStart:], text, removedFirst, punctuationOnly)) {
			return false
		}
		// Classify only newly appended bytes. Once a line contains prose,
		// further removals cannot make its retained prefix punctuation-only.
		if last := strings.LastIndexByte(text, '\n'); last >= 0 {
			lineStart = out.Len() + last + 1
			punctuationOnly = strings.Trim(text[last+1:], blockPunctuation) == ""
		} else if punctuationOnly {
			punctuationOnly = strings.Trim(text, blockPunctuation) == ""
		}
		out.WriteString(text)
		afterRemoval = false
		return true
	}
	for from := 0; from < len(s); {
		rest := s[from:]
		match := pattern.FindStringSubmatchIndex(rest)
		if match == nil {
			if !write(rest) {
				return s, false
			}
			break
		}
		retained := string(pattern.ExpandString(nil, replacement, rest, match))
		if !write(rest[:match[0]]) || !write(retained) {
			return s, false
		}
		// Each supported replacement is empty or a literal prefix of
		// the match. Keep the original outer neighbors across adjacent
		// removed decorations until another surviving fragment is seen.
		removed := rest[match[0]+len(retained) : match[1]]
		if removed != "" {
			if !afterRemoval {
				removedFirst, _ = utf8.DecodeRuneInString(removed)
			}
			removedLast, _ = utf8.DecodeLastRuneInString(removed)
			afterRemoval = true
		}
		from += match[1]
	}
	if afterRemoval && (!stableDecorationBoundary(out.String(), "", removedFirst, removedLast) ||
		createsBlockBoundary(out.String()[lineStart:], "", removedFirst, punctuationOnly)) {
		return s, false
	}
	return out.String(), true
}

// CompactFindingDetail drops only provider presentation that repeats or
// decorates the finding: CodeRabbit's agent-prompt block (a restatement of the
// same finding), HTML comments, icon markup and the HTML around a list-item
// finding. The finding prose is kept.
func CompactFindingDetail(detail string) string {
	keepIndent := leadingIndentedList(detail)
	out, original, ok := protectQuotedCode(detail)
	if !ok {
		return detail
	}
	// Each presentation transformation is best effort. Preserve the
	// original if deleting decoration would alter a delimiter boundary.
	for _, decoration := range []struct {
		pattern     *regexp.Regexp
		replacement string
	}{{agentPromptBlock, ""}, {htmlComment, ""}, {pictureTag, "$1"}} {
		out, ok = stripPresentationDecoration(out, decoration.pattern, decoration.replacement)
		if !ok {
			return detail
		}
	}
	// A decoration can legitimately remove a protected escaped closer
	// along with its wrapper. What survives HTML restoration is the
	// Markdown marker count the converter must preserve exactly.
	if strings.Count(out, original.prefix) > original.markdownCount+original.htmlCount {
		return detail
	}
	out = original.html.Replace(out)
	remaining := strings.Count(out, original.prefix)
	if remaining > original.markdownCount {
		return detail
	}
	out, ok = unwrapHTMLItem(trimCompactDetail(out, keepIndent), original.prefix)
	// A refused conversion or synthesized marker must never corrupt the
	// original finding. In particular, preserve the unmodified detail even
	// if provider decoration was already removed before conversion failed.
	if !ok || !original.intact(out, remaining) || original.joinedMarkers(out) {
		return detail
	}
	// The HTML converter emits Markdown code blocks too. Protect those before
	// normalizing whitespace, then restore the original quoted spans.
	keepIndent = keepIndent || leadingIndentedList(out)
	out, converted, ok := protectQuotedCode(out)
	if !ok {
		return detail
	}
	out = extraBlankLines.ReplaceAllString(out, "\n\n")
	if !converted.intact(out, converted.markdownCount+converted.htmlCount) {
		return detail
	}
	out = converted.html.Replace(converted.markdown.Replace(trimCompactDetail(out, keepIndent)))
	if !original.intact(out, remaining) || original.joinedMarkers(out) {
		return detail
	}
	return original.markdown.Replace(out)
}

// ViewReviewEvidence returns a page of findings and, when compact, finding
// detail without provider decoration and without the reviewed file list.
func ViewReviewEvidence(e ReviewEvidence, o ReviewEvidenceViewOptions) ReviewEvidenceView {
	all := e.Capture.Findings
	from := min(max(o.FindingFrom, 0), len(all))
	end := len(all)
	if o.FindingLimit > 0 && o.FindingLimit < end-from {
		end = from + o.FindingLimit
	}
	page := make([]ReviewEvidenceFinding, 0, end-from)
	for _, finding := range all[from:end] {
		if o.Compact {
			finding.Detail = CompactFindingDetail(finding.Detail)
		}
		page = append(page, finding)
	}
	info := ReviewEvidenceViewInfo{FindingFrom: from, FindingsReturned: len(page), FindingsTotal: len(all), Compact: o.Compact, ReviewedFilesTotal: len(e.Capture.ReviewedFiles)}
	if end < len(all) {
		next := end
		info.NextFindingFrom = &next
	}
	info.Note = "Finding indexes are the stored zero-based indexes used by decide/fix calls."
	if o.Compact {
		info.Note += " Compact view: removal of CodeRabbit agent-prompt blocks, HTML comments, icons and wrapper HTML is best effort; unsafe conversions retain the original detail. reviewed_files is empty; read without compact for the full stored text."
	}
	e.Capture.Findings = page
	if o.Compact {
		e.Capture.ReviewedFiles = []string{}
	}
	return ReviewEvidenceView{ReviewEvidence: e, View: info}
}
