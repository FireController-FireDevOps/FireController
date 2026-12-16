package reviewprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const architectureStart = "<!-- actionable-architecture-row:start -->"
const architectureEnd = "<!-- actionable-architecture-row:end -->"
const architectureKind = "architecture"

const architectureHeading = "### Architecture review"

var architectureHeader = regexp.MustCompile(`^### Architecture review \(([1-9][0-9]{0,2})\)$`)

// Marker words can occur in ordinary detail. Recognize the comment token
// prefix (including malformed marker payloads) rather than prose mentions.
var architectureMarkerSyntax = regexp.MustCompile(`<!--[ \t]*(?:cr-comment|actionable-architecture-row)(?:[: \t]|-->|$)`)

var architectureBadge = regexp.MustCompile(`^<sub><picture><source media="\(prefers-color-scheme: dark\)" srcset="https://[^"<>\s]+" /><source media="\(prefers-color-scheme: light\)" srcset="https://[^"<>\s]+" /><img width="[1-9][0-9]{0,2}" height="[1-9][0-9]{0,2}" alt="(Trivial|Minor|Major|Critical)" src="https://[^"<>\s]+" /></picture></sub> (.+)$`)

// Architecture markers have authority at review-body level only. In
// particular, a details prompt can contain verbatim review-shaped examples.
// Track Markdown HTML block containers; inline badge markup is not a scope.
// Match complete tags before considering scope. A tag-shaped string in a
// quoted attribute belongs to the containing token, not to the scope stack.
var architectureHTMLTag = regexp.MustCompile(`(?i)<(/?)([a-z][a-z0-9-]*)(?:[ \t\r\n](?:[^<>"']|"[^"]*"|'[^']*')*)?>`)
var architectureHTMLStart = regexp.MustCompile(`(?i)^<([a-z][a-z0-9-]*)(?:[ \t]|$)`)
var architectureHTMLScope = regexp.MustCompile(`(?i)^(?:address|article|aside|blockquote|body|caption|center|dd|details|dialog|div|dl|dt|fieldset|figure|figcaption|footer|form|h[1-6]|header|hgroup|html|iframe|li|main|menu|nav|noembed|noframes|ol|p|script|section|style|summary|table|template|tbody|td|tfoot|th|thead|tr|ul)$`)

func startsArchitectureHTMLScope(text string) bool {
	match := architectureHTMLTag.FindStringSubmatchIndex(text)
	return match != nil && match[0] == 0 && architectureHTMLScope.MatchString(text[match[4]:match[5]])
}

// architectureScopeText masks complete, same-line Markdown code spans
// without changing offsets or the original detail text. Unpaired runs are
// left literal. Scope tags in prose outside a span still contribute.
func architectureScopeText(line string) string {
	ticks := hostedBacktickRun.FindAllStringIndex(line, -1)
	if len(ticks) < 2 {
		return line
	}
	next := make([]int, len(ticks))
	lastByLength := make(map[int]int)
	for i := len(ticks) - 1; i >= 0; i-- {
		width := ticks[i][1] - ticks[i][0]
		next[i] = lastByLength[width]
		lastByLength[width] = i + 1
	}
	tags := architectureHTMLTag.FindAllStringIndex(line, -1)
	tagIndex := 0
	var masked []byte
	for i := 0; i < len(ticks); i++ {
		start := ticks[i][0]
		for tagIndex < len(tags) && tags[tagIndex][1] <= start {
			tagIndex++
		}
		if next[i] == 0 || tagIndex < len(tags) && tags[tagIndex][0] <= start {
			continue // No same-line close, or run inside an HTML attribute.
		}
		backslashes := 0
		for j := start - 1; j >= 0 && line[j] == '\\'; j-- {
			backslashes++
		}
		if backslashes%2 != 0 {
			continue
		}
		i = next[i] - 1
		if masked == nil {
			masked = []byte(line)
		}
		for j := start; j < ticks[i][1]; j++ {
			masked[j] = ' '
		}
	}
	if masked == nil {
		return line
	}
	return string(masked)
}

type architectureScopeTag struct {
	name    string
	closing bool
}

func architectureScopeTags(line string) []architectureScopeTag {
	var scopes []architectureScopeTag
	text := architectureScopeText(line)
	for _, tag := range architectureHTMLTag.FindAllStringSubmatchIndex(text, -1) {
		if publicationMarkdownEscaped(line, tag[0]) {
			continue
		}
		name := text[tag[4]:tag[5]]
		if architectureHTMLScope.MatchString(name) {
			scopes = append(scopes, architectureScopeTag{strings.ToLower(name), text[tag[2]:tag[3]] == "/"})
		}
	}
	return scopes
}

func architectureClosesParagraph(tag string) bool {
	switch tag {
	case "address", "article", "aside", "blockquote", "details", "div", "dl", "fieldset", "figcaption", "figure", "footer", "form",
		"h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "main", "menu", "nav", "ol", "p", "section", "table", "ul":
		return true
	}
	return false
}

// Only known block parents that can contain a terminal paragraph may
// imply its end tag. This is not a general stack recovery rule.
func architectureParagraphParent(tag string) bool {
	switch tag {
	case "article", "aside", "blockquote", "body", "dd", "details", "dialog", "div",
		"fieldset", "figcaption", "figure", "footer", "form", "header", "li", "main",
		"nav", "section", "td", "th":
		return true
	}
	return false
}

type architectureRow struct {
	severity, detail string
	start, end       int
}

// architectureScopeLines uses the same bounded inline ownership rules as the
// publication lexer. Keep one element per source line; caller offsets still
// belong to the original body and are never used to slice the masked body.
func architectureScopeLines(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", " ")
	return strings.Split(publicationMaskInlineCode(body), "\n")
}

func readArchitectureRows(body string, lines []findingLine) (rows []architectureRow, header int, valid bool) {
	header, expected, rowStart, detailStart := -1, -1, -1, -1
	var severity string
	var scope []string
	scopeLines := architectureScopeLines(body)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.hidden || line.quote != 0 || line.text == "" {
			continue
		}
		scopeText := strings.TrimSpace(scopeLines[i])
		// A block opener's attributes can extend to adjacent lines. Keep
		// finding offsets and detail intact; join only the scope token.
		if prefix := architectureHTMLStart.FindStringSubmatch(scopeText); prefix != nil &&
			architectureHTMLScope.MatchString(prefix[1]) && !startsArchitectureHTMLScope(scopeText) {
			for n := 0; n < 8 && i+1 < len(lines) && len(line.text) <= 4096; n++ {
				next := lines[i+1]
				if next.hidden || next.quote != 0 || next.text == "" {
					break
				}
				scopeText += "\n" + strings.TrimSpace(scopeLines[i+1])
				line.text += "\n" + next.text
				i++
				if startsArchitectureHTMLScope(scopeText) {
					break
				}
			}
			if len(line.text) > 4096 || !startsArchitectureHTMLScope(scopeText) {
				return nil, -1, false
			}
		}
		nested := len(scope) != 0
		// A block already open can close after prose, but its closing line
		// remains nested. Outside a block, inline tags cannot open a scope.
		if nested || startsArchitectureHTMLScope(scopeText) {
			for _, tag := range architectureScopeTags(scopeText) {
				name := tag.name
				nested = true
				if !tag.closing {
					// A paragraph can end implicitly at the next block start.
					// Never pop past the immediate paragraph to find a match.
					if len(scope) > 0 && scope[len(scope)-1] == "p" && architectureClosesParagraph(name) {
						scope = scope[:len(scope)-1]
					}
					scope = append(scope, name)
				} else if len(scope) > 0 && scope[len(scope)-1] == name {
					scope = scope[:len(scope)-1]
				} else if architectureParagraphParent(name) && len(scope) >= 2 &&
					scope[len(scope)-1] == "p" && scope[len(scope)-2] == name {
					// A terminal child paragraph may omit its end tag.
					// Never skip a required close or search farther up.
					scope = scope[:len(scope)-2]
				}
			}
		}
		if nested {
			continue
		}
		if suffix, ok := strings.CutPrefix(scopeText, architectureHeading); ok &&
			strings.HasPrefix(strings.TrimLeft(suffix, " \t"), "(") {
			m := architectureHeader.FindStringSubmatch(line.text)
			if m == nil || header >= 0 || rowStart >= 0 {
				return nil, -1, false
			}
			header = i
			expected, _ = strconv.Atoi(m[1])
			continue
		}
		switch {
		case scopeText == architectureStart && line.text == architectureStart:
			if header < 0 || rowStart >= 0 {
				return nil, -1, false
			}
			rowStart, detailStart = i, -1
			severity = ""
		case scopeText == architectureEnd && line.text == architectureEnd:
			if rowStart < 0 || detailStart < 0 {
				return nil, -1, false
			}
			// Remove only the delimiter right before the end marker. Hidden
			// examples, quoted prose, and blank lines are still retained detail.
			detail := strings.TrimSuffix(strings.TrimSuffix(body[detailStart:line.start], "\n"), "\r")
			if len(detail) > 16<<10 || !validBody(detail) {
				return nil, -1, false
			}
			rows = append(rows, architectureRow{severity: severity, detail: detail, start: rowStart, end: i})
			rowStart = -1
		default:
			if rowStart < 0 {
				continue
			}
			if detailStart < 0 {
				m := architectureBadge.FindStringSubmatchIndex(line.text)
				if m == nil {
					return nil, -1, false
				}
				severity = line.text[m[2]:m[3]]
				raw := body[line.start:line.end]
				detailStart = line.start + len(raw) - len(strings.TrimLeftFunc(raw, unicode.IsSpace)) + m[4]
			} else if architectureMarkerSyntax.MatchString(scopeText) {
				// Additional visible finding markers at row level are ambiguous.
				return nil, -1, false
			}
		}
	}
	// Unterminated markup is incomplete evidence, never an empty or
	// fully verified architecture inventory.
	return rows, header, len(scope) == 0 && rowStart < 0 && (header < 0 || len(rows) == expected)
}

func (d *findingDecoder) addArchitecture(row architectureRow, reviewID int64) {
	sum := sha256.Sum256([]byte(architectureKind + "\n" + row.severity + "\n" + row.detail))
	fingerprint := hex.EncodeToString(sum[:])[:24]
	if d.seen[fingerprint] {
		d.fail("finding_fingerprint_repeated")
		return
	}
	if len(d.inventory.Findings) >= 100 {
		d.fail("finding_inventory_limit")
		return
	}
	title, _, _ := strings.Cut(row.detail, "\n")
	title = strings.TrimSuffix(title, "\r")
	if len(title) > 470 {
		for len(title) > 470 {
			_, n := utf8.DecodeLastRuneInString(title)
			title = title[:len(title)-n]
		}
		title += "…"
	}
	d.seen[fingerprint] = true
	d.inventory.Findings = append(d.inventory.Findings, HostedFinding{
		Kind: architectureKind, ReviewID: reviewID, Fingerprint: fingerprint, Title: "Architecture: " + title, Detail: row.detail, Severity: findingSeverity(row.severity),
		SourceKey: "hosted-review:" + strconv.FormatInt(reviewID, 10) + ":" + architectureKind + ":" + fingerprint,
	})
}
