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

var architectureHeader = regexp.MustCompile(`^### Architecture review \(([1-9][0-9]{0,2})\)$`)
var architectureBadge = regexp.MustCompile(`^<sub><picture><source media="\(prefers-color-scheme: dark\)" srcset="https://[^"<>\s]+" /><source media="\(prefers-color-scheme: light\)" srcset="https://[^"<>\s]+" /><img width="[1-9][0-9]{0,2}" height="[1-9][0-9]{0,2}" alt="(Trivial|Minor|Major|Critical)" src="https://[^"<>\s]+" /></picture></sub> (.+)$`)

// Architecture markers have authority at review-body level only. In
// particular, a details prompt can contain verbatim review-shaped examples.
// Track Markdown HTML block containers; inline badge markup is not a scope.
var architectureHTMLScope = regexp.MustCompile(`(?i)<(/?)(address|article|aside|blockquote|body|caption|center|dd|details|dialog|div|dl|dt|fieldset|figure|figcaption|footer|form|h[1-6]|header|hgroup|html|iframe|li|main|menu|nav|noembed|noframes|ol|p|script|section|style|summary|table|template|tbody|td|tfoot|th|thead|tr|ul)(?:[ \t][^<>]*)?>`)

func startsArchitectureHTMLScope(text string) bool {
	match := architectureHTMLScope.FindStringIndex(text)
	return match != nil && match[0] == 0
}

type architectureRow struct {
	severity, detail string
	start, end       int
}

func readArchitectureRows(body string, lines []findingLine) (rows []architectureRow, header int, valid bool) {
	header, expected, rowStart, detailStart := -1, -1, -1, -1
	var severity string
	var scope []string
	for i, line := range lines {
		if line.hidden || line.quote != 0 || line.text == "" {
			continue
		}
		nested := len(scope) != 0
		// A block already open can close after prose, but its closing line
		// remains nested. Outside a block, inline tags cannot open a scope.
		if nested || startsArchitectureHTMLScope(line.text) {
			for _, tag := range architectureHTMLScope.FindAllStringSubmatch(line.text, -1) {
				nested = true
				name := strings.ToLower(tag[2])
				if tag[1] != "/" {
					scope = append(scope, name)
				} else if len(scope) > 0 && scope[len(scope)-1] == name {
					scope = scope[:len(scope)-1]
				} else if name == "details" && len(scope) >= 2 &&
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
		if strings.HasPrefix(line.text, "### Architecture review") {
			m := architectureHeader.FindStringSubmatch(line.text)
			if m == nil || header >= 0 || rowStart >= 0 {
				return nil, -1, false
			}
			header = i
			expected, _ = strconv.Atoi(m[1])
			continue
		}
		switch line.text {
		case architectureStart:
			if header < 0 || rowStart >= 0 {
				return nil, -1, false
			}
			rowStart, detailStart = i, -1
			severity = ""
		case architectureEnd:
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
			} else if strings.Contains(line.text, "cr-comment") || strings.Contains(line.text, "actionable-architecture-row") {
				// Additional visible finding markers at row level are ambiguous.
				return nil, -1, false
			}
		}
	}
	return rows, header, rowStart < 0 && (header < 0 || len(rows) == expected)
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
