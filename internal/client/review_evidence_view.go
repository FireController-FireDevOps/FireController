package client

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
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
	pictureTag       = regexp.MustCompile(`(?s)<picture>.*?</picture>\s?`)
	extraBlankLines  = regexp.MustCompile(`\n{3,}`)
	quotedHTMLCode   = regexp.MustCompile(`(?s)^(?:<pre><code(?: class="language-[\w-]+")?>.*?</code></pre>|<code>.*?</code>)`)
	decorationStart  = regexp.MustCompile(`(?s)^(?:<!-- ai-agent-prompt:start -->.*?<!-- ai-agent-prompt:end -->|<!--.*?-->|<picture>.*?</picture>\s?)`)
	// An escaped prompt marker is a literal comment, not a whole prompt.
	escapedDecorationStart = regexp.MustCompile(`(?s)^(?:<!--.*?-->|<picture>.*?</picture>\s?|</picture>)`)
)

// htmlItemParts are the pieces of a finding CodeRabbit wrote as one HTML list
// item with a <div> per paragraph (FireController #236, 24 Dec 2026).
var htmlItemParts = regexp.MustCompile("(?s)```.*?```" +
	`|<pre><code(?: class="language-([\w-]+)")?>(.*?)</code></pre>` +
	`|<code>.*?</code>` +
	`|<a href="([^"<>\s]+)">([^<>]*)</a>` +
	`|\s*</?(?:ol|ul|li)>\s*|<hr>|</?(?:div|details|summary|strong|em|code)>|&(?:#[0-9]+|#[xX][0-9A-Fa-f]+|[A-Za-z][A-Za-z0-9]*);`)

// unwrapHTMLItem writes only that exact shape as the Markdown CodeRabbit's
// other findings use. Escaped tags in the prose stay as the text they stand for.
func unwrapHTMLItem(detail string) string {
	if !strings.HasPrefix(detail, "<li><div>") {
		return detail
	}
	var out strings.Builder
	from := 0
	type htmlList struct {
		ordered   bool
		items     int
		itemStart int // end of the marker for the current open item; -1 otherwise
	}
	var lists []htmlList // the open lists, outermost first
	innerEnd := -1       // where the last list inside another one ended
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
	for _, m := range htmlItemParts.FindAllStringSubmatchIndex(detail, -1) {
		out.WriteString(detail[from:m[0]])
		from = m[1]
		switch part := detail[m[0]:m[1]]; {
		case strings.HasPrefix(part, "```"):
			out.WriteString(part)
		case m[4] >= 0:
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
				out.WriteString("\n\n" + indent)
			}
			out.WriteString(fence + language + "\n" + indent + strings.ReplaceAll(body, "\n", "\n"+indent) + "\n" + indent + fence + "\n\n")
		case strings.HasPrefix(part, "<code>") && strings.HasSuffix(part, "</code>"):
			body := html.UnescapeString(part[len("<code>") : len(part)-len("</code>")])
			fence := codeDelimiter(body, 1)
			if strings.HasPrefix(body, "`") || strings.HasSuffix(body, "`") ||
				(strings.HasPrefix(body, " ") && strings.HasSuffix(body, " ") && strings.TrimSpace(body) != "") {
				body = " " + body + " "
			}
			out.WriteString(fence + body + fence)
		case m[6] >= 0:
			out.WriteString(markdownHTMLLink(detail[m[8]:m[9]], detail[m[6]:m[7]]))
		case part[0] == '&':
			decoded := html.UnescapeString(part)
			// Markdown resolves entities as literal text after recognizing
			// its syntax. Do not promote prose punctuation to tags, links,
			// comments, code, or block markers. Code bodies decode separately.
			if strings.ContainsAny(decoded, "\\`*_{}[]<>()#+-.!|&:~=\" \r\n\t") {
				out.WriteString(part)
			} else {
				out.WriteString(decoded)
			}
		default:
			part = strings.TrimSpace(part)
			switch tag := strings.Trim(part, "</>"); tag {
			case "ol", "ul":
				switch {
				case part[1] != '/':
					if lists = append(lists, htmlList{ordered: tag == "ol", itemStart: -1}); len(lists) > 1 {
						out.WriteString("\n")
						continue
					}
				case len(lists) > 1:
					lists, innerEnd = lists[:len(lists)-1], m[1]
					continue
				default:
					lists = nil
				}
				out.WriteString("\n\n")
			case "li":
				switch {
				case len(lists) == 0:
					out.WriteString("\n\n")
				case part[1] == '/':
					lists[len(lists)-1].itemStart = -1
					if m[0] != innerEnd {
						out.WriteString("\n")
					}
				default:
					for _, outer := range lists[:len(lists)-1] {
						out.WriteString(strings.Repeat(" ", len(marker(outer))))
					}
					lists[len(lists)-1].items++
					out.WriteString(marker(lists[len(lists)-1]))
					lists[len(lists)-1].itemStart = out.Len()
				}
			case "div":
				if part == "<div>" && len(lists) > 0 {
					item := &lists[len(lists)-1]
					if item.itemStart >= 0 {
						// The first paragraph starts at the marker; later
						// paragraphs continue under the item's content.
						if out.Len() != item.itemStart {
							out.WriteString("\n\n")
							out.WriteString(itemIndent())
						}
						continue
					}
				}
				out.WriteString("\n\n")
			case "strong":
				out.WriteString("**")
			case "em":
				out.WriteString("_")
			case "code":
				out.WriteString("`")
			default:
				out.WriteString("\n\n")
			}
		}
	}
	out.WriteString(detail[from:])
	return out.String()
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
		line = line[quoteBytes:]
		contentStart := pos + quoteBytes
		indent := contentStart + len(line) - len(strings.TrimLeft(line, " \t"))
		columns := markdownColumns(s[contentStart:indent])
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

var markdownListPrefix = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])[ \t]+`)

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

func markdownIndent(line string) int {
	return markdownColumns(line[:len(line)-len(strings.TrimLeft(line, " \t"))])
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
			if markdownIndent(body) < required {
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

// Do not skip past an escaped closing marker: the protection pass must
// reach it before the decoration regexes run. A real opener without a real
// closer remains an ordinary comment, not a prompt spanning finding prose.
func decorationEnd(s string, start int) int {
	match := decorationStart.FindStringIndex(s[start:])
	if match == nil {
		return start
	}
	end := start + match[1]
	const promptStart, promptEnd = "<!-- ai-agent-prompt:start -->", "<!-- ai-agent-prompt:end -->"
	if strings.HasPrefix(s[start:end], promptStart) && strings.HasSuffix(s[start:end], promptEnd) &&
		markdownEscaped(s, end-len(promptEnd)) {
		return start + len(promptStart)
	}
	if strings.HasPrefix(s[start:end], "<picture>") {
		closing := start + strings.LastIndex(s[start:end], "</picture>")
		if markdownEscaped(s, closing) {
			return start
		}
	}
	return end
}

// protectQuotedCode hides quoted Markdown and supported HTML code from the
// presentation-only regexes. Separate HTML replacements let the list-item
// converter still render its own code elements after decorations are removed.
func protectQuotedCode(s string) (string, *strings.Replacer, *strings.Replacer) {
	// Pick a marker absent from the source; restoration is literal and single-pass.
	prefix := "\x00fc-quoted-code:"
	for strings.Contains(s, prefix) {
		prefix += "_"
	}
	var markdown, htmlCode []string
	var out strings.Builder
	// Index the next equal-length backtick run once. Unmatched inline delimiters
	// do not make us repeatedly search the entire remaining finding.
	nextRun, lastRun := map[int]int{}, map[int]int{}
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		end := sameByteRun(s, i)
		if prev, ok := lastRun[end-i]; ok {
			nextRun[prev] = i
		}
		lastRun[end-i] = i
		i = end
	}
	from, listIndent := 0, 0
	var listIndents []int
	paragraph := false
	fenceStart, fenceBase, quoteDepth := -1, 0, 0
	rawItem := strings.HasPrefix(strings.TrimSpace(s), "<li><div>")
	for i := 0; i < len(s); {
		end := i
		replacements := &markdown
		// HTML wrappers use indentation for layout. In a Markdown list,
		// code needs four columns beyond the item's continuation indent.
		if i == 0 || s[i-1] == '\n' {
			line, _, _ := strings.Cut(s[i:], "\n")
			quoteBytes, depth := markdownQuotePrefix(line, -1)
			if depth != quoteDepth {
				listIndent, paragraph = 0, false
				listIndents = listIndents[:0]
			}
			quoteDepth = depth
			line = line[quoteBytes:]
			indent := markdownIndent(line)
			content := len(line) - len(strings.TrimLeft(line, " \t"))
			if !rawItem {
				// Nonblank outdents close only the list containers they leave.
				// A marker may start up to three columns beyond its parent.
				if strings.Trim(line, " \t\r") != "" {
					for len(listIndents) > 0 && indent < listIndents[len(listIndents)-1] {
						listIndents = listIndents[:len(listIndents)-1]
						paragraph = false
					}
					listIndent = 0
					if len(listIndents) > 0 {
						listIndent = listIndents[len(listIndents)-1]
					}
				}
				for indent <= listIndent+3 {
					marker := markdownListPrefix.FindString(line[content:])
					if marker == "" {
						break
					}
					paragraph = false
					content += len(marker)
					width := indent + len(strings.TrimRight(marker, " \t"))
					indent = advanceMarkdownColumns(indent, marker)
					listIndent = indent
					// With five or more columns after the marker only the
					// first is list padding. The rest belong to the code.
					if indent-width >= 5 {
						listIndent = width + 1
					}
					listIndents = append(listIndents, listIndent)
				}
				body := strings.TrimRight(line[content:], " \t\r")
				if !paragraph && body != "" && indent >= listIndent+4 {
					end = indentedCodeEnd(s, i+quoteBytes+len(line), listIndent+4, quoteDepth)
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
				if match := escapedDecorationStart.FindStringIndex(s[i:]); match != nil {
					end = i + match[1]
					break
				}
			}
			if match := quotedHTMLCode.FindStringIndex(s[i:]); match != nil {
				end, replacements = i+match[1], &htmlCode
			} else if decoration := decorationEnd(s, i); decoration != i {
				// Leave actual provider decoration intact for later removal.
				i = decoration
				continue
			}
		case '`', '~':
			runEnd := sameByteRun(s, i)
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
				if close, ok := nextRun[i]; ok && !markdownEscaped(s, i) && !strings.Contains(s[runEnd:close], "\n\n") {
					end = close + runEnd - i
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
		*replacements = append(*replacements, marker, s[i:end])
		from, i = end, end
	}
	out.WriteString(s[from:])
	return out.String(), strings.NewReplacer(markdown...), strings.NewReplacer(htmlCode...)
}

// CompactFindingDetail drops only provider presentation that repeats or
// decorates the finding: CodeRabbit's agent-prompt block (a restatement of the
// same finding), HTML comments, icon markup and the HTML around a list-item
// finding. The finding prose is kept.
func CompactFindingDetail(detail string) string {
	out, restoreMarkdown, restoreHTML := protectQuotedCode(detail)
	out = agentPromptBlock.ReplaceAllString(out, "")
	out = htmlComment.ReplaceAllString(out, "")
	out = pictureTag.ReplaceAllString(out, "")
	out = unwrapHTMLItem(strings.TrimSpace(restoreHTML.Replace(out)))
	// The HTML converter emits Markdown code blocks too. Protect those before
	// normalizing whitespace, then restore the original quoted spans.
	out, restoreConverted, restoreUnwrappedHTML := protectQuotedCode(out)
	out = extraBlankLines.ReplaceAllString(out, "\n\n")
	return restoreMarkdown.Replace(restoreUnwrappedHTML.Replace(restoreConverted.Replace(strings.TrimSpace(out))))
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
		info.Note += " Compact view: CodeRabbit agent-prompt blocks, HTML comments, icons and wrapper HTML are left out of detail and reviewed_files is empty; read without compact for the full stored text."
	}
	e.Capture.Findings = page
	if o.Compact {
		e.Capture.ReviewedFiles = []string{}
	}
	return ReviewEvidenceView{ReviewEvidence: e, View: info}
}
