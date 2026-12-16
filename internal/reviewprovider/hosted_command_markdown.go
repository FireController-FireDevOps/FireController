package reviewprovider

import (
	"regexp"
	"slices"
	"strings"
)

var publicationStandaloneMarkdownBlock = regexp.MustCompile(`^(?:#{1,6}(?:[ \t]|$)|(?:(?:[ \t]*-){3,}|(?:[ \t]*_){3,}|(?:[ \t]*\*){3,})[ \t]*$|(?:=+|-+)[ \t]*$)`)
var publicationMarkdownListItem = regexp.MustCompile(`^([-+*]|([0-9]{1,9})([.)]))[ \t]+`)

// Standard block HTML can interrupt a paragraph. Custom-tag-only blocks start
// only outside one. Both leave their entire raw block unparsed through a blank
// line (CommonMark 0.31.2, HTML block kinds 6 and 7).
var publicationBlockHTML = regexp.MustCompile(`(?i)^</?(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)(?:[ \t]|/?>|$)`)

const publicationMarkupSpace = `[ \t]*(?:\r?\n[ \t]*)?`
const publicationMarkupAttribute = `[a-zA-Z_:][a-zA-Z0-9_.:-]*(?:` + publicationMarkupSpace +
	`=` + publicationMarkupSpace + "(?:[^ \t\r\n\"'=<>`]+|\"[^\"]*\"|'[^']*'))?"
const publicationInlineHTMLTag = `</[a-zA-Z][a-zA-Z0-9-]*` + publicationMarkupSpace + `>|<[a-zA-Z][a-zA-Z0-9-]*(?:(?:[ \t]+|[ \t]*\r?\n[ \t]*)` +
	publicationMarkupAttribute + `)*` + publicationMarkupSpace + `/?>`
const publicationAutolinkDomainPart = `[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?`

var publicationInlineOwner = regexp.MustCompile(publicationInlineHTMLTag +
	`|<[a-zA-Z][a-zA-Z0-9+.-]{1,31}:[^\x00-\x20<>]*>` +
	"|<[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@" + publicationAutolinkDomainPart +
	`(?:\.` + publicationAutolinkDomainPart + `)*>`)
var publicationRawTextHTML = regexp.MustCompile(`(?i)^<(pre|script|style|textarea)(?:[ \t>]|$)`)

// Recognize the bounded, plain forms of link and reference destinations. A
// markup owner cannot consume a preceding code opener or a backtick in a
// link label; nested label/destination syntax is not inferred here.
const publicationPlainLinkLabel = "[^\\[\\]\\\\\\x00-\\x1f`<>]+"
const publicationPlainLinkDestination = "[^\\x00-\\x20()<>\\\\]+"

// A title is a single bounded quoted or parenthesized token. Its backticks
// belong to the link, not to the surrounding Markdown paragraph.
const publicationPlainLinkTitle = `(?:[ \t]+(?:"(?:[^"\\\r\n]|\\[^\r\n])*"|'(?:[^'\\\r\n]|\\[^\r\n])*'|\((?:[^()\\\r\n]|\\[^\r\n])*\)))?`

var publicationLinkOwner = regexp.MustCompile(
	`\[` + publicationPlainLinkLabel + `\]\([ \t]*(?:` + publicationPlainLinkDestination + `|<(?:` + publicationPlainLinkDestination + `)?>)` + publicationPlainLinkTitle + `[ \t]*\)` +
		`|^(?: {0,3}\[` + publicationPlainLinkLabel + `\]:[ \t]*(?:` + publicationPlainLinkDestination + `|<(?:` + publicationPlainLinkDestination + `)?>)` + publicationPlainLinkTitle + `[ \t]*(?:\r?\n|$))+`,
)
var publicationStandaloneHTML = regexp.MustCompile(`^(?:` + publicationInlineHTMLTag + `)[ \t]*$`)

// publicationMaskInlineCode is a command-only lexer. It keeps exact line
// boundaries and masks code bytes with non-space sentinels so neither commands
// nor HTML tokens can be made by joining text across a literal span.
func publicationMaskInlineCode(body string) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	if !strings.ContainsRune(body, '`') {
		return body
	}
	masked := []byte(body)
	start, offset := 0, 0
	hiddenComment, rawHTML, blockComment := false, false, false
	var fence byte
	var fenceLength int
	var rawTextClose string
	var orderedDelimiter string
	var orderedIndent int
	for _, raw := range strings.SplitAfter(body, "\n") {
		line := strings.TrimRight(raw, "\r\n")
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		end := offset + len(raw)
		blank := strings.Trim(trimmed, " \t") == ""
		if blockComment {
			if strings.Contains(raw, "-->") {
				blockComment, hiddenComment = false, false
			}
			start, offset = end, end
			continue
		}
		if rawTextClose != "" {
			if strings.Contains(strings.ToLower(raw), rawTextClose) {
				rawTextClose = ""
			}
			start, offset = end, end
			continue
		}
		if rawHTML && !blank {
			publicationTrackRawComments(raw, &hiddenComment)
			start, offset = end, end
			continue
		}
		rawHTML = false
		marker, width := publicationFenceDelimiter(trimmed, indent)
		if fence != 0 {
			if marker == fence && width >= fenceLength && publicationFenceClosingSuffix(trimmed[width:]) {
				fence = 0
			}
			start, offset = end, end
			continue
		}
		html := publicationHTMLBlockTag.FindStringIndex(trimmed)
		indentedBlock := offset == start && (indent > 3 || strings.HasPrefix(trimmed, "\t"))
		interruptible := indent <= 3 && !strings.HasPrefix(trimmed, "\t")
		htmlBlock := interruptible && (publicationBlockHTML.MatchString(trimmed) ||
			offset == start && !publicationRawTextHTML.MatchString(trimmed) && publicationStandaloneHTML.MatchString(trimmed))
		opaque := marker != 0 || indentedBlock || htmlBlock || interruptible && (strings.HasPrefix(trimmed, ">") || html != nil && html[0] == 0)
		standalone := blank || interruptible && (publicationStandaloneMarkdownBlock.MatchString(trimmed) ||
			strings.HasPrefix(trimmed, "<!--"))
		rawText := publicationRawTextHTML.FindStringSubmatch(trimmed)
		rawTextBlock := indent <= 3 && rawText != nil
		list := false
		if item := publicationMarkdownListItem.FindStringSubmatch(trimmed); indent <= 3 && item != nil {
			markerHasText := strings.TrimSpace(trimmed[len(item[0]):]) != ""
			orderedContinuation := item[3] != "" && orderedDelimiter == item[3] && orderedIndent == indent
			interruptsParagraph := markerHasText && (item[2] == "" || strings.TrimLeft(item[2], "0") == "1")
			list = offset == start || orderedContinuation || interruptsParagraph
			if list {
				orderedDelimiter, orderedIndent = item[3], indent
			}
		}
		if opaque || standalone || rawTextBlock {
			orderedDelimiter = ""
		}
		if opaque || standalone || rawTextBlock || list {
			publicationMaskCodeBlock(body[start:offset], masked[start:offset], &hiddenComment)
			start = offset
			if interruptible && strings.HasPrefix(trimmed, "<!--") && !hiddenComment {
				if !strings.Contains(raw, "-->") {
					blockComment, hiddenComment = true, true
				}
				start = end
			} else if hiddenComment || standalone {
				publicationMaskCodeBlock(raw, masked[offset:end], &hiddenComment)
				start = end
			} else if opaque || rawTextBlock {
				if rawTextBlock {
					closing := "</" + strings.ToLower(rawText[1]) + ">"
					if !strings.Contains(strings.ToLower(raw), closing) {
						rawTextClose = closing
					}
				}
				if marker != 0 {
					fence, fenceLength = marker, width
				}
				rawHTML = htmlBlock
				if rawHTML {
					publicationTrackRawComments(raw, &hiddenComment)
				}
				start = end
			}
		}
		offset = end
	}
	publicationMaskCodeBlock(body[start:], masked[start:], &hiddenComment)
	return string(masked)
}

func publicationTrackRawComments(line string, hidden *bool) {
	// The visibility pass still tracks comments in raw blocks. Keep this
	// preparatory pass in sync, without interpreting backticks in raw HTML.
	for line != "" {
		marker := "<!--"
		if *hidden {
			marker = "-->"
		}
		at := strings.Index(line, marker)
		if at < 0 {
			return
		}
		*hidden = !*hidden
		line = line[at+len(marker):]
	}
}

// CommonMark closing fences permit only ASCII spaces and tabs after the run.
func publicationFenceClosingSuffix(suffix string) bool {
	return strings.Trim(suffix, " \t") == ""
}

func publicationFenceDelimiter(trimmed string, indent int) (byte, int) {
	if indent > 3 || len(trimmed) < 3 || trimmed[0] != '`' && trimmed[0] != '~' {
		return 0, 0
	}
	n := 1
	for n < len(trimmed) && trimmed[n] == trimmed[0] {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	if trimmed[0] == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0
	}
	return trimmed[0], n
}

func publicationMaskCodeBlock(block string, masked []byte, hiddenComment *bool) {
	ticks := hostedBacktickRun.FindAllStringIndex(block, -1)
	next := make([]int, len(ticks))
	lastByLength := make(map[int]int)
	for i := len(ticks) - 1; i >= 0; i-- {
		width := ticks[i][1] - ticks[i][0]
		openerWidth := width
		if publicationMarkdownEscaped(block, ticks[i][0]) {
			openerWidth--
		}
		next[i] = lastByLength[openerWidth]
		lastByLength[width] = i + 1
	}
	owners := append(publicationInlineOwner.FindAllStringIndex(block, -1), publicationLinkOwner.FindAllStringIndex(block, -1)...)
	slices.SortFunc(owners, func(a, b []int) int { return a[0] - b[0] })
	offset, open := 0, strings.Index(block, "<!--")
	for i, owner := 0, 0; offset < len(block); {
		if *hiddenComment {
			close := strings.Index(block[offset:], "-->")
			if close < 0 {
				return
			}
			offset += close + len("-->")
			*hiddenComment = false
			open = publicationNextComment(block, offset)
		}
		for i < len(ticks) && ticks[i][0] < offset {
			i++
		}
		for owner < len(owners) && owners[owner][0] < offset {
			owner++
		}
		// Markup that starts first owns any backticks inside it.
		// If a code opener starts first, its closer is still matched in the
		// raw text; HTML-looking content inside code stays literal.
		if owner < len(owners) && (i == len(ticks) || owners[owner][0] < ticks[i][0]) &&
			(open < 0 || owners[owner][0] < open) {
			token := owners[owner]
			owner++
			if !publicationMarkdownEscaped(block, token[0]) {
				offset = token[1]
				if open >= 0 && open < offset {
					open = publicationNextComment(block, offset)
				}
			}
			continue
		}
		if open >= 0 && (i == len(ticks) || open < ticks[i][0]) {
			offset = open + len("<!--")
			*hiddenComment = true
			continue
		}
		if i == len(ticks) {
			break
		}
		start := ticks[i][0]
		if publicationMarkdownEscaped(block, start) {
			start++ // Only the first byte of the original run was escaped.
		}
		if next[i] == 0 {
			i++
			continue
		}
		i = next[i] - 1
		offset = ticks[i][1]
		for pos := start; pos < offset; pos++ {
			if masked[pos] != '\r' && masked[pos] != '\n' {
				masked[pos] = 0
			}
		}
		if open >= 0 && open < offset {
			open = publicationNextComment(block, offset)
		}
		i++
	}
}

func publicationMarkdownEscaped(block string, at int) bool {
	backslashes := 0
	for pos := at - 1; pos >= 0 && block[pos] == '\\'; pos-- {
		backslashes++
	}
	return backslashes%2 != 0
}

func publicationNextComment(block string, offset int) int {
	if next := strings.Index(block[offset:], "<!--"); next >= 0 {
		return offset + next
	}
	return -1
}
