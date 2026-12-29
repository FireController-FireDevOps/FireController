// Package plaintext takes the markup out of text shown where it cannot be drawn.
package plaintext

import (
	"regexp"
	"strings"
)

var (
	markupTags  = regexp.MustCompile(`^</?[a-zA-Z][a-zA-Z0-9-]*(?:[ \t][^<>\n]*|/?)>`)
	markupLinks = regexp.MustCompile(`^\[([^\[\]\n]*)\]\([^()\s]*\)`)
)

// Equal-length backtick runs delimit code spans. Link each run to its next
// equal-length run once, avoiding repeated scans of unmatched delimiters.
// An empty line ends an inline paragraph.
func codeSpanEnds(text string) map[int]int {
	next := make(map[int]int)
	previous := make(map[int]int)
	// A run after an escaped first tick can open at its suffix, but only
	// a later full run can close it. Keep all such candidates until their
	// next full run so they do not shadow an earlier ordinary opener.
	partial := make(map[int][]int)
	lineOnlySpace := false
	for i := 0; i < len(text); {
		switch text[i] {
		case '\n':
			if lineOnlySpace {
				clear(previous)
				clear(partial)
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
			for _, opening := range partial[end-i] {
				next[opening] = i
			}
			delete(partial, end-i)
			previous[end-i] = i
			if end-i > 1 && escapedDelimiter(text, i) {
				partial[end-i-1] = append(partial[end-i-1], i+1)
			}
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

// Strip drops the Markdown and HTML that would crowd a short line of text, and
// link targets too when links is set. It strips only outside literal code. A real HTML
// comment consumes its contents before any code delimiters inside it can be
// interpreted. Keep the original spacing around removed markup.
func Strip(text string, links bool) string {
	if !strings.ContainsAny(text, "<*[`") {
		return text
	}
	out, _ := stripRange(text, 0, len(text), codeSpanEnds(text), strings.LastIndex(text, "-->"), links)
	return out
}

// A prospective link label must be parsed against the original text, not a
// sliced copy: a literal span or comment may cross the apparent closing ']'
// and make the proposed link invalid. Reject only that candidate and let the
// outer scan consume the original construct. Labels cannot nest links here.
func stripRange(text string, start, limit int, ends map[int]int, lastCommentEnd int, links bool) (string, bool) {
	var out strings.Builder
	out.Grow(limit - start)
	for i := start; i < limit; {
		switch text[i] {
		case '`':
			end := i + 1
			for end < len(text) && text[end] == '`' {
				end++
			}
			if escapedDelimiter(text, i) {
				// The escape consumes only the first tick; the suffix can open.
				out.WriteByte(text[i])
				i++
				continue
			}
			if closeAt, ok := ends[i]; ok {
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
				if link := markupLinks.FindStringSubmatchIndex(text[i:]); link != nil &&
					!escapedDelimiter(text, i+link[3]) && !escapedDelimiter(text, i+link[1]-1) {
					label, complete := stripRange(text, i+link[2], i+link[3], ends, lastCommentEnd, false)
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
