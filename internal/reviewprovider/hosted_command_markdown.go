package reviewprovider

import (
	"regexp"
	"strings"
)

var publicationStandaloneMarkdownBlock = regexp.MustCompile(`^(?:#{1,6}(?:[ \t]|$)|(?:[ \t]*[-*_]){3,}[ \t]*$|(?:=+|-+)[ \t]*$)`)
var publicationMarkdownListItem = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])[ \t]+`)

// publicationMaskInlineCode is a command-only lexer. It keeps exact line
// boundaries and masks code bytes with non-space sentinels so neither commands
// nor HTML tokens can be made by joining text across a literal span.
func publicationMaskInlineCode(body string) string {
	if !strings.ContainsRune(body, '`') {
		return body
	}
	masked := []byte(body)
	start, offset := 0, 0
	hiddenComment := false
	var fence byte
	var fenceLength int
	for _, raw := range strings.SplitAfter(body, "\n") {
		line := strings.TrimRight(raw, "\r\n")
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		end := offset + len(raw)
		marker, width := publicationFenceDelimiter(trimmed, indent)
		if fence != 0 {
			if marker == fence && width >= fenceLength && strings.TrimSpace(trimmed[width:]) == "" {
				fence = 0
			}
			start, offset = end, end
			continue
		}
		html := publicationHTMLBlockTag.FindStringIndex(trimmed)
		indentedBlock := offset == start && (indent > 3 || strings.HasPrefix(trimmed, "\t"))
		opaque := marker != 0 || indentedBlock || strings.HasPrefix(trimmed, ">") || html != nil && html[0] == 0
		standalone := strings.Trim(trimmed, " \t") == "" || publicationStandaloneMarkdownBlock.MatchString(trimmed) ||
			indent <= 3 && strings.HasPrefix(trimmed, "<!--")
		list := publicationMarkdownListItem.MatchString(trimmed)
		if opaque || standalone || list {
			publicationMaskCodeBlock(body[start:offset], masked[start:offset], &hiddenComment)
			start = offset
			if hiddenComment || standalone {
				publicationMaskCodeBlock(raw, masked[offset:end], &hiddenComment)
				start = end
			} else if opaque {
				if marker != 0 {
					fence, fenceLength = marker, width
				}
				start = end
			}
		}
		offset = end
	}
	publicationMaskCodeBlock(body[start:], masked[start:], &hiddenComment)
	return string(masked)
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
	return trimmed[0], n
}

func publicationMaskCodeBlock(block string, masked []byte, hiddenComment *bool) {
	ticks := hostedBacktickRun.FindAllStringIndex(block, -1)
	next := make([]int, len(ticks))
	lastByLength := make(map[int]int)
	for i := len(ticks) - 1; i >= 0; i-- {
		width := ticks[i][1] - ticks[i][0]
		next[i] = lastByLength[width]
		lastByLength[width] = i + 1
	}
	offset, open := 0, strings.Index(block, "<!--")
	for i := 0; offset < len(block); {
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
		if open >= 0 && (i == len(ticks) || open < ticks[i][0]) {
			offset = open + len("<!--")
			*hiddenComment = true
			continue
		}
		if i == len(ticks) {
			break
		}
		start := ticks[i][0]
		backslashes := 0
		for pos := start - 1; pos >= 0 && block[pos] == '\\'; pos-- {
			backslashes++
		}
		if next[i] == 0 || backslashes%2 != 0 {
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

func publicationNextComment(block string, offset int) int {
	if next := strings.Index(block[offset:], "<!--"); next >= 0 {
		return offset + next
	}
	return -1
}
