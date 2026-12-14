package reviewprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const architectureStart = "<!-- actionable-architecture-row:start -->"
const architectureEnd = "<!-- actionable-architecture-row:end -->"
const architectureKind = "architecture"

var architectureHeader = regexp.MustCompile(`^### Architecture review \(([1-9][0-9]{0,2})\)$`)
var architectureBadge = regexp.MustCompile(`^<sub><picture><source media="\(prefers-color-scheme: dark\)" srcset="https://[^"<>\s]+" /><source media="\(prefers-color-scheme: light\)" srcset="https://[^"<>\s]+" /><img width="[1-9][0-9]{0,2}" height="[1-9][0-9]{0,2}" alt="(Trivial|Minor|Major|Critical)" src="https://[^"<>\s]+" /></picture></sub> (.+)$`)

type architectureRow struct {
	severity, detail string
	start, end       int
}

func readArchitectureRows(lines []findingLine) (rows []architectureRow, header int, valid bool) {
	header, expected, rowStart := -1, -1, -1
	var detail []string
	var severity string
	for i, line := range lines {
		if line.hidden || line.quote != 0 || line.text == "" {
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
			rowStart = i
			detail = nil
			severity = ""
		case architectureEnd:
			if rowStart < 0 || severity == "" {
				return nil, -1, false
			}
			body := strings.Join(detail, "\n")
			if !validBody(body) || len(body) > 16<<10 {
				return nil, -1, false
			}
			rows = append(rows, architectureRow{severity: severity, detail: body, start: rowStart, end: i})
			rowStart = -1
		default:
			if rowStart < 0 {
				continue
			}
			if severity == "" {
				m := architectureBadge.FindStringSubmatch(line.text)
				if m == nil {
					return nil, -1, false
				}
				severity = m[1]
				detail = append(detail, m[2])
			} else {
				// Nested finding markers or tags are ambiguous, not separate authority.
				if strings.Contains(line.text, "cr-comment") || strings.Contains(line.text, "actionable-architecture-row") {
					return nil, -1, false
				}
				detail = append(detail, line.text)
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
