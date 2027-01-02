package reviewprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CodeRabbit's Security Architecture Review (seen from 12 Dec 2026) reports
// PR-level findings that have no file or line. A review body lists them as
// "### Architecture review (N)" rows, as "#### Architecture Findings" severity
// groups or as a plain "### 🏛️ Architecture findings (N)" list; a run that
// posts no review lists them in the standing summary's architecture section
// and says so in its status line.
// They are findings like any other: FireController imports them with kind
// "architecture", no path and no lines, rather than dropping them (#170).

const architectureFindingKind = "architecture"

// standingArchitectureStatus is the standing status line of a run whose only
// published result is its architecture findings.
const standingArchitectureStatus = "Architecture findings still apply to this revision. See Security Architecture Review."

var architectureReviewHeader = regexp.MustCompile(`^### Architecture review \(([1-9][0-9]{0,2})\)$`)
var architectureRowBadge = regexp.MustCompile(`^<sub><picture>.*alt="(Trivial|Minor|Major|Critical)".*</picture></sub> (.+)$`)
var architectureExampleTag = regexp.MustCompile(`(?i)</?(?:pre|code|blockquote)(?:[ \t>]|$)`)
var architectureFence = regexp.MustCompile("^(?:`{3,}|~{3,})")
var architectureStandingItem = regexp.MustCompile(`^- \*\*(Trivial|Minor|Major|Critical) · ([a-z][a-z -]{0,40}) · ([a-z][a-z -]{0,40}):\*\* (.+)$`)

var architectureRiskLabel = regexp.MustCompile(`^<summary><strong>Security architecture risk:</strong> <strong>` + standingPicture + ` (?:Minimal|Low|Moderate|High|Critical)</strong> · up to <code>([a-f0-9]{5})</code>(?: · Partial coverage)?</summary>$`)

// architectureRiskHead returns the head prefix of the one architecture risk
// label in a standing summary.
func architectureRiskHead(body string) (string, bool) {
	head, found := "", 0
	lines, sound := findingLines(body)
	for _, l := range lines {
		if !l.hidden && l.quote == 0 && strings.Contains(l.text, "Security architecture risk:</strong>") {
			m := architectureRiskLabel.FindStringSubmatch(l.text)
			if m == nil {
				return "", false
			}
			head, found = m[1], found+1
		}
	}
	return head, sound && found == 1
}

// mergeRiskPresent reports whether a summary carries any part of CodeRabbit's
// Merge Risk section, whose coverage proof is then required.
func mergeRiskPresent(body string) bool {
	return strings.Contains(body, "Merge Risk") || strings.Contains(body, "final_review_risk")
}

// ArchitectureFinding is one architecture finding as CodeRabbit wrote it.
type ArchitectureFinding struct {
	Severity, Text string
}

func architectureFingerprint(f ArchitectureFinding) string {
	sum := sha256.Sum256([]byte(architectureFindingKind + "\n" + f.Severity + "\n" + f.Text))
	return hex.EncodeToString(sum[:])[:24]
}

const groupedArchitectureHeading = "#### Architecture Findings"
const architectureRowStart = "<!-- actionable-architecture-row:start -->"
const architectureRowEnd = "<!-- actionable-architecture-row:end -->"

const groupedArchitectureBadge = `<sub><picture>[^
]*<img [^<>]*alt="(Trivial|Minor|Major|Critical)"[^<>]*></picture></sub>`

var groupedArchitectureCount = regexp.MustCompile(`^<summary>&nbsp;&nbsp;` + groupedArchitectureBadge + ` · ([1-9][0-9]{0,2})</summary>$`)

// A title may show code (FireController #237, 24 Dec 2026) and end with a note
// such as "Also flagged inline." (FireMUD #3584).
const groupedArchitectureTitleText = `((?:[^<>]|<code>[^<>]+</code>)+)(?:<em>[^<>]+</em>)?`

var groupedArchitectureTitle = regexp.MustCompile(`^` + groupedArchitectureBadge + ` · ` + groupedArchitectureTitleText + `$`)
var singletonArchitectureSummary = regexp.MustCompile(`^<summary>&nbsp;&nbsp;` + groupedArchitectureBadge + ` · ` + groupedArchitectureTitleText + `</summary>$`)

// bulletedArchitectureHeader heads the rows as a plain list, one per line
// (FireController #223, 21 Dec 2026). The emoji may change.
var bulletedArchitectureHeader = regexp.MustCompile(`^### (?:[^\w\s]+ )?Architecture findings \(([1-9][0-9]{0,2})\)$`)
var bulletedArchitectureRow = regexp.MustCompile(`^- \*\*(Trivial|Minor|Major|Critical)\*\* — (\S.*)$`)

// architectureRows reads every architecture finding a review body lists. ok is
// false when a list cannot be read in full.
func architectureRows(body string) ([]ArchitectureFinding, bool) {
	bulleted, ok := bulletedArchitectureRows(body)
	if !ok {
		return nil, false
	}
	rows, ok := markedArchitectureRows(body)
	if !ok {
		return nil, false
	}
	return append(bulleted, rows...), true
}

// bulletedArchitectureRows reads the plain list, which ends at the next
// heading or block. Any other line, or a count that disagrees, is unreadable.
func bulletedArchitectureRows(body string) (rows []ArchitectureFinding, ok bool) {
	if !strings.Contains(body, " Architecture findings (") {
		return nil, true
	}
	lines, sound := findingLines(body)
	declared, listing := 0, false
	for _, l := range lines {
		if !l.hidden && l.quote == 0 {
			if m := bulletedArchitectureHeader.FindStringSubmatch(l.text); m != nil {
				if declared > 0 {
					return nil, false
				}
				declared, _ = strconv.Atoi(m[1])
				listing = true
				continue
			}
		}
		if !listing || l.text == "" {
			continue
		}
		if l.hidden && !l.code && strings.TrimSpace(l.countText) == "" {
			continue // A comment does not end the list.
		}
		if !l.hidden && l.quote == 0 && (strings.HasPrefix(l.text, "#") || strings.HasPrefix(l.text, "<details") || strings.HasPrefix(l.text, "**Actionable comments posted")) {
			listing = false
			continue
		}
		m := bulletedArchitectureRow.FindStringSubmatch(l.text)
		if m == nil || l.hidden || l.quote != 0 || len(rows) >= 100 {
			return nil, false
		}
		rows = append(rows, ArchitectureFinding{Severity: m[1], Text: strings.TrimSpace(m[2])})
	}
	return rows, declared == len(rows) && (sound || declared == 0)
}

// severityRow is a list row that opens with a bold severity.
var severityRow = regexp.MustCompile(`^(?:[-*+]|[0-9]{1,3}[.)]|<li(?: [^<>]*)?>)\s*(?:\*\*|__|<strong>|<b>)[^\w<>*]{0,8}(?:Trivial|Minor|Major|Critical)\b`)

// unreadSeverityRows counts the visible severity rows of a review that are in
// no imported finding, whatever heading they stand under.
func (d *findingDecoder) unreadSeverityRows(publication HostedPublication) int {
	unread := 0
	for _, batch := range publication.Batches {
		lines, _ := findingLines(batch.Body)
		// Text matching is not an occurrence-level provenance proof. Repeated
		// visible rows must remain held until their ownership can be proven.
		seenRows := map[string]bool{}
		for _, l := range lines {
			text := strings.TrimSpace(l.countText)
			if l.code || !severityRow.MatchString(text) {
				continue
			}
			if seenRows[text] {
				unread++
				continue
			}
			seenRows[text] = true
			if m := bulletedArchitectureRow.FindStringSubmatch(text); m != nil && d.seen[architectureFingerprint(ArchitectureFinding{Severity: m[1], Text: strings.TrimSpace(m[2])})] {
				continue
			}
			if !slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool { return f.ReviewID == batch.ID && findingStates(f, text) }) {
				unread++
			}
		}
	}
	return unread
}

// findingStates reports whether a finding's own text, from its title on, holds
// this line. What stands before the title can belong to a section above it.
func findingStates(f HostedFinding, text string) bool {
	title := rawPlain(f.Title)
	// A title the text does not repeat marks no beginning.
	titled := !strings.Contains(rawPlain(f.Detail), title)
	for line := range strings.SplitSeq(f.Detail, "\n") {
		titled = titled || strings.Contains(rawPlain(line), title)
		if titled && strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func markedArchitectureRows(body string) ([]ArchitectureFinding, bool) {
	if !strings.Contains(body, groupedArchitectureHeading) {
		return listedArchitectureRows(body)
	}
	lines, sound := findingLines(body)
	if !sound {
		return nil, false
	}
	heading, layout, layouts := -1, -1, 0
	for i, line := range lines {
		if line.code || line.quote != 0 {
			continue
		}
		if line.text == hostedActionableLayoutMarker && line.hidden {
			layout = i
			layouts++
		}
		if !line.hidden && line.text == groupedArchitectureHeading {
			if heading >= 0 {
				return nil, false
			}
			heading = i
		}
	}
	if heading < 0 {
		return listedArchitectureRows(body)
	}
	// These two formats are alternatives, not independent inventories.
	if layouts != 1 || layout >= heading || strings.Contains(body, "### Architecture review (") {
		return nil, false
	}

	i := heading + 1
	next := func(hidden bool) string {
		for i < len(lines) {
			line := lines[i]
			i++
			if line.code || line.quote != 0 {
				return ""
			}
			if line.text != "" {
				if line.hidden != hidden {
					return ""
				}
				return line.text
			}
		}
		return ""
	}
	if next(false) != "<dl><dd>" {
		return nil, false
	}
	var rows []ArchitectureFinding
	// The markers hold one row; a list item shares their lines.
	readMarked := func(severity, before, after string) bool {
		if next(true) != before+architectureRowStart ||
			next(true) != "<!-- severity:"+strings.ToLower(severity)+" -->" {
			return false
		}
		text, div := strings.CutPrefix(next(false), "<div>")
		text, endDiv := strings.CutSuffix(text, "</div>")
		text = strings.TrimSpace(text)
		if !div || !endDiv || text == "" || len(text) > MaxFindingDetailBytes ||
			next(true) != architectureRowEnd+after {
			return false
		}
		rows = append(rows, ArchitectureFinding{Severity: severity, Text: text})
		return true
	}
	readRow := func(severity string) bool {
		return next(false) == "<dl><dd>" && readMarked(severity, "", "") && next(false) == "</dd></dl>"
	}
	// A severity can repeat: CodeRabbit splits rows by category, so one
	// review can carry "Major" twice (FireMUD #3552, 21 Dec 2026). Every row
	// marker must still be read below, so no block can be skipped.
	for section := next(false); section != "</dd></dl>"; section = next(false) {
		if section != "<details>" {
			return nil, false
		}
		summary := next(false)
		group := groupedArchitectureCount.FindStringSubmatch(summary)
		if group == nil {
			// A one-finding block uses its title in the summary instead
			// of a numeric group.
			single := singletonArchitectureSummary.FindStringSubmatch(summary)
			if single == nil || len(rows) >= 100 ||
				!strings.ContainsFunc(strings.TrimSpace(single[2]), func(r rune) bool { return r < '0' || r > '9' }) ||
				!readRow(single[1]) || next(false) != "</details>" {
				return nil, false
			}
			continue
		}
		if next(false) != "<dl><dd>" {
			return nil, false
		}
		declared, _ := strconv.Atoi(group[2])
		if declared > 100-len(rows) {
			return nil, false
		}
		// The rows are titled one by one, or untitled items of one list
		// (FireMUD #3655, 27 Dec 2026).
		first := next(false)
		for j := range declared {
			if first == "<ol>" {
				if !readMarked(group[1], "<li>", "</li>") {
					return nil, false
				}
				continue
			}
			if j > 0 {
				first = next(false)
			}
			title := groupedArchitectureTitle.FindStringSubmatch(first)
			if title == nil || title[1] != group[1] || !readRow(group[1]) {
				return nil, false
			}
		}
		if first == "<ol>" && next(false) != "</ol>" {
			return nil, false
		}
		if next(false) != "</dd></dl>" || next(false) != "</details>" {
			return nil, false
		}
	}
	// No rows elsewhere can silently disappear when the grouped format wins.
	// An inline item's "Architecture context" row explains that inline
	// finding, which is imported on its own, so it is not an architecture
	// finding (FireMUD #3438, 21 Dec 2026).
	listed, sound := withoutInlineArchitectureContext(body)
	if len(rows) == 0 || !sound || strings.Count(listed, architectureRowStart) != len(rows) ||
		strings.Count(listed, architectureRowEnd) != len(rows) {
		return nil, false
	}
	return rows, true
}

// CodeRabbit writes the context block's label with or without a badge.
var inlineArchitectureContext = regexp.MustCompile(`<summary>&nbsp;&nbsp;(?:<sub><picture>[^\n]*</picture></sub> · )?Architecture context</summary>`)

// listedArchitectureRows reads a review without the grouped heading. Its
// inline items may still carry Architecture context rows (FireMUD #3606).
func listedArchitectureRows(body string) ([]ArchitectureFinding, bool) {
	listed, sound := withoutInlineArchitectureContext(body)
	if !sound {
		return nil, false
	}
	return legacyArchitectureRows(listed)
}

var inlineArchitectureSectionHeading = regexp.MustCompile(`^#{1,4}(?:[ \t]|$)`)

// withoutInlineArchitectureContext removes each inline item's Architecture
// context block. sound is false unless every block sits in the Inline Comments
// section and holds exactly one complete row.
func withoutInlineArchitectureContext(body string) (string, bool) {
	if !inlineArchitectureContext.MatchString(body) {
		return body, true
	}
	lines, sound := findingLines(body)
	if !sound {
		return "", false
	}
	var out strings.Builder
	cursor, lineIndex := 0, 0
	inline, seenInline := false, false
	for {
		found := inlineArchitectureContext.FindStringIndex(body[cursor:])
		if found == nil {
			out.WriteString(body[cursor:])
			return out.String(), true
		}
		at := cursor + found[0]
		contextVisible := false
		for lineIndex < len(lines) && lines[lineIndex].start <= at {
			l := lines[lineIndex]
			visible := !l.hidden && l.quote == 0
			if visible && inlineArchitectureSectionHeading.MatchString(l.text) {
				inline = !seenInline && l.text == "#### Inline Comments"
				seenInline = seenInline || inline
			}
			if at < l.end {
				contextVisible = visible
			}
			lineIndex++
		}
		end := strings.Index(body[at:], "</details>")
		if !inline || !contextVisible || end < 0 {
			return "", false
		}
		blockEnd := at + end
		block := body[at:blockEnd]
		if strings.Count(block, architectureRowStart) != 1 || strings.Count(block, architectureRowEnd) != 1 || strings.Contains(block, "<details>") {
			return "", false
		}
		for lineIndex < len(lines) && lines[lineIndex].start < blockEnd {
			l := lines[lineIndex]
			if !l.hidden && l.quote == 0 && inlineArchitectureSectionHeading.MatchString(l.text) {
				return "", false
			}
			lineIndex++
		}
		out.WriteString(body[cursor:at])
		cursor = blockEnd
	}
}

// legacyArchitectureRows reads the architecture rows of a review body. ok is false
// when a declared count disagrees with its rows or a row cannot be read.
func legacyArchitectureRows(body string) (rows []ArchitectureFinding, ok bool) {
	declared, inRow, fence := -1, false, ""
	exampleDepth := 0
	var row []string
	lines, sound := findingLines(body)
	if !sound {
		return nil, false
	}
	for _, l := range lines {
		line := strings.TrimSuffix(body[l.start:l.end], "\r")
		trimmed := strings.TrimSpace(line)
		// Parsed examples cannot establish row boundaries. Retain their
		// original text in an already open finding.
		if l.code || l.quote != 0 || l.inComment {
			if inRow {
				row = append(row, strings.TrimRight(line, " \t"))
			}
			continue
		}
		// Keep legacy HTML code and blockquote ownership as well.
		code := fence != ""
		if !code {
			code = exampleDepth > 0
			for _, tag := range architectureExampleTag.FindAllString(findingPreStructuralText(trimmed), -1) {
				if strings.HasPrefix(tag, "</") {
					exampleDepth = max(0, exampleDepth-1)
				} else {
					exampleDepth++
				}
			}
		}
		if marks := architectureFence.FindString(trimmed); !code {
			fence, code = marks, marks != ""
		} else if fence != "" && strings.HasPrefix(marks, fence) && marks == trimmed {
			fence = ""
		}
		if code {
			if inRow {
				row = append(row, strings.TrimRight(line, " \t"))
			}
			continue
		}
		switch {
		case trimmed == architectureRowStart:
			if inRow {
				return nil, false
			}
			inRow, row = true, nil
		case trimmed == architectureRowEnd:
			if !inRow || len(row) == 0 {
				return nil, false
			}
			m := architectureRowBadge.FindStringSubmatch(row[0])
			if m == nil {
				return nil, false
			}
			text := strings.TrimSpace(strings.Join(append([]string{m[2]}, row[1:]...), "\n"))
			if text == "" {
				return nil, false
			}
			rows = append(rows, ArchitectureFinding{Severity: m[1], Text: text})
			inRow = false
		case inRow:
			if trimmed != "" {
				row = append(row, trimmed)
			}
		default:
			if m := architectureReviewHeader.FindStringSubmatch(trimmed); m != nil {
				if declared >= 0 {
					return nil, false
				}
				declared, _ = strconv.Atoi(m[1])
			}
		}
	}
	if inRow || fence != "" || declared < 0 && len(rows) > 0 || declared >= 0 && declared != len(rows) {
		return nil, false
	}
	return rows, true
}

// standingArchitecture reads the "**Architecture findings**" list inside the
// standing summary's architecture section. present reports whether the
// section exists; ok is false when it exists but cannot be read.
func standingArchitecture(body string) (items []ArchitectureFinding, present, ok bool) {
	start, end := -1, -1
	lines, sound := findingLines(body)
	for _, l := range lines {
		if l.quote != 0 || l.code || l.inComment {
			continue
		}
		switch l.text {
		case "<!-- architecture_review_start -->":
			if start >= 0 {
				return nil, true, false
			}
			start = l.start
		case "<!-- architecture_review_end -->":
			if end >= 0 {
				return nil, true, false
			}
			end = l.start
		}
	}
	if start < 0 && end < 0 {
		// An unread marker is not a proven absent architecture section.
		if strings.Contains(body, "<!-- architecture_review_start -->") || strings.Contains(body, "<!-- architecture_review_end -->") {
			return nil, true, false
		}
		return nil, false, true
	}
	if !sound || start < 0 || end < start {
		return nil, true, false
	}
	listed, inList, gap := false, false, false
	for _, l := range lines {
		if l.start <= start || l.start >= end {
			continue
		}
		line := strings.TrimSpace(strings.TrimSuffix(body[l.start:l.end], "\r"))
		if l.hidden || l.code || l.quote != 0 {
			// Mixed visible text on a comment line is not an authoritative
			// row, and a possible unseen finding cannot make a clean list.
			visible := strings.TrimSpace(l.countText)
			if !l.code && l.quote == 0 && (architectureStandingItem.MatchString(visible) || severityRow.MatchString(visible)) {
				return nil, true, false
			}
			if inList && len(items) > 0 {
				items[len(items)-1].Text += "\n" + line
			} else if architectureStandingItem.MatchString(l.text) || severityRow.MatchString(l.text) {
				return nil, true, false
			}
			continue
		}
		switch {
		case line == "**Architecture findings**":
			if listed {
				return nil, true, false
			}
			listed, inList = true, true
		case strings.EqualFold(strings.TrimSuffix(line, ":"), "Architecture findings"):
			// An explicit list label outside the supported standing grammar
			// is unread inventory, not proof that the section has no findings.
			return nil, true, false
		case !inList:
			if architectureStandingItem.MatchString(line) || severityRow.MatchString(line) {
				return nil, true, false // an unread finding outside the recognised list
			}
		case line == "":
			// A Markdown list can have blank lines between bullets.
			gap = len(items) > 0
		case strings.HasPrefix(line, "- "):
			gap = false
			m := architectureStandingItem.FindStringSubmatch(line)
			if m == nil {
				return nil, true, false
			}
			items = append(items, ArchitectureFinding{Severity: m[1], Text: m[2] + " · " + m[3] + ": " + strings.TrimSpace(m[4])})
		case severityRow.MatchString(line):
			// A visible severity row must be read as a finding, never as
			// continuation text or the line that terminates the list.
			return nil, true, false
		case gap && len(items) > 0 && strings.HasPrefix(body[l.start:l.end], "  "):
			// Indented prose belongs to the current bullet, not the closing
			// narrative. Preserve the paragraph boundary in its detail.
			items[len(items)-1].Text += "\n\n" + line
			gap = false
		case gap:
			inList = false
		case len(items) > 0:
			items[len(items)-1].Text += "\n" + line
		default:
			return nil, true, false
		}
	}
	return items, true, true
}

// architectureFinding turns one architecture finding into an inventory entry.
func architectureHostedFinding(f ArchitectureFinding, reviewID int64) HostedFinding {
	title, _, _ := strings.Cut(f.Text, "\n")
	const label = "Architecture: "
	if short, cut := shortTitle(title, 200, maxHostedTitleBytes-len(label)); cut {
		title = short + "…"
	}
	return HostedFinding{Kind: architectureFindingKind, ReviewID: reviewID, Fingerprint: architectureFingerprint(f), Title: label + title, Severity: findingSeverity(f.Severity)}
}

// recordArchitecture adds one architecture finding. A finding repeated in two
// reviews of the same run is one finding.
func (d *findingDecoder) recordArchitecture(f ArchitectureFinding, reviewID, summaryID int64) {
	finding := architectureHostedFinding(f, reviewID)
	if d.seen[finding.Fingerprint] {
		return
	}
	// A marked publication stays keyed to the submitted review, including
	// when its PR-level findings were published in the paired standing comment.
	// Name that actual source in the detail, outside the item's fingerprint.
	if summaryID > 0 && reviewID > 0 {
		info := d.inventory.Publication.ReviewInfoSummary
		f.Text += "\n\nFrom CodeRabbit standing comment " + strconv.FormatInt(summaryID, 10) + " updated " + info.Summary.UpdatedAt.UTC().Format(time.RFC3339Nano) + " (run " + info.ProviderRunID + ")."
	}
	if len(f.Text) > MaxFindingDetailBytes {
		d.fail("finding_detail_limit")
		return
	}
	if len(d.inventory.Findings) >= 100 {
		d.fail("finding_inventory_limit")
		return
	}
	d.seen[finding.Fingerprint] = true
	if summaryID > 0 && reviewID == 0 {
		finding.CommentID = summaryID
		finding.SourceKey = "hosted-summary:" + strconv.FormatInt(summaryID, 10) + ":" + finding.Fingerprint
	} else {
		finding.SourceKey = "hosted-review:" + strconv.FormatInt(reviewID, 10) + ":" + architectureFindingKind + ":" + finding.Fingerprint
	}
	finding.Detail = f.Text
	d.inventory.Findings = append(d.inventory.Findings, finding)
}

// architecture adds a review body's architecture rows.
func (d *findingDecoder) architecture(review HostedReview) {
	rows, ok := architectureRows(review.Body)
	if !ok {
		d.fail("architecture_format_unsupported")
		return
	}
	for _, row := range rows {
		d.recordArchitecture(row, review.ID, 0)
	}
}

// bodyOnlyReview reports a review body in the actionable layout whose only
// findings sit in the body itself, as architecture rows (FireController #166)
// or an "Outside the diff" section (#162, 12 Dec 2026): it declares no inline
// findings, so its inline count is zero. Attached roots still fail the count,
// and the finding decoder must still read every body finding.
func bodyOnlyReview(body string) bool {
	if !strings.Contains(body, hostedActionableLayoutMarker) || strings.Contains(body, "<!-- actionable-inline:") || strings.Contains(body, "actionable comment") || strings.Contains(body, "Actionable comments posted") {
		return false
	}
	rows, ok := architectureRows(body)
	if !ok {
		return false
	}
	outside, additional, marked := 0, 0, false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if fallbackOutsideTheDiff.MatchString(line) {
			outside++
		}
		if fallbackCompactAdditional.MatchString(line) {
			additional++
		}
		marked = marked || hasFindingMarker(line)
	}
	// Body items carry cr-comment markers only inside a declared Outside the
	// diff or compact Additional comments group.
	if outside > 1 || outside == 0 && additional == 0 && marked {
		return false
	}
	return len(rows) > 0 || outside == 1 || additional > 0
}
