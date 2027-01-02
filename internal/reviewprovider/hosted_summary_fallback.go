package reviewprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// The summary fallback reads a CodeRabbit review body whose layout the strict
// decoder does not know. It keeps only facts that survive layout changes:
//
//   - every cr-comment fingerprint marker outside code and quoted examples is
//     one finding, and it must have a file and line range;
//   - an unmarked "`first-last`:" item under a "path: N" file group is one
//     finding, fingerprinted by its content like the strict decoder does;
//   - a recognised category or file-group count must equal its items.
//
// Headings, badges and icons only hint at an item's kind, severity and file.
// Anything else (prose, banners, new blocks, reordering) is ignored. A marker
// it cannot place, or a recognised count that disagrees, fails the decode so
// the import blocks for attention instead of dropping a finding.

// CodeRabbit may follow a fingerprint with one attribution label naming what
// prompted the finding ("Source: Path instructions", "Source: Learnings",
// "Source: Pipeline failures", or "Sources: Coding guidelines, Path
// instructions" for several). The label is not part of the finding identity.
// A proposed fix may close right before the fingerprint, on its line
// (FireController #223, 22 Dec 2026).
var fallbackMarker = regexp.MustCompile(`^(?:</div>|</blockquote>|</details>|\s)*<!-- cr-comment:v1:([a-f0-9]{24}) -->(?:<div><em>Sources?: [^<>]{1,300}</em></div>)?(?:</li>|</div>|</blockquote>|</details>|\s)*$`)
var fallbackStrong = regexp.MustCompile(`<strong>(.+?)</strong>`)
var fallbackTag = regexp.MustCompile(`<[^<>]*>`)
var fallbackHTMLLocation = regexp.MustCompile(`<code>([^<>\s]+)</code>,? lines? <code>([0-9]+)(?:\s*(?:-|–|to)\s*([0-9]+))?</code>`)
var fallbackTickLocation = regexp.MustCompile("`([^`\\s]+):([0-9]+)(?:-([0-9]+))?`")
var fallbackBadge = regexp.MustCompile(`alt="([A-Za-z ]+)"`)

const hostedActionableLayoutMarker = "<!-- actionable-findings-layout:v1 -->"

var fallbackActionableGroup = regexp.MustCompile(`^<summary><sub><picture>.*review-finding-badges-v1/no-dot-v2/.*</picture></sub> ([1-9][0-9]*)</summary>$`)
var fallbackActionableInline = regexp.MustCompile(`^<li><!-- actionable-inline:[a-f0-9]{64} --><a href="https://github\.com/[^"<>]+">.+</a></li>$`)

// fallbackOutsideTheDiff heads the actionable layout's outside-diff section
// (FireController #162, 12 Dec 2026). Each item is one "<details open>" block
// whose location line sits above its agent prompt.
// fallbackCompactAdditional is the compact "Additional comments · N" group
// CodeRabbit lists under "#### Inline Comments" (FireMUD #3580). Its items are
// full review-body findings with a cr-comment marker and no attached comment. A
// review can hold two: a list, and one quoting its items by file (#203).
var fallbackCompactAdditional = regexp.MustCompile(`^<summary>&nbsp;&nbsp;<sub><picture>[^\n]*<img [^<>]*alt="Additional comments"[^<>]*></picture></sub> · ([1-9][0-9]{0,2})</summary>(?:<blockquote>)?$`)
var fallbackItemSeverity = regexp.MustCompile(` · <strong>(Critical|Major|Minor|Trivial)</strong> · `)
var fallbackOutsideTheDiff = regexp.MustCompile(`^### Outside the diff \(([1-9][0-9]{0,2})\)$`)
var fallbackCounts = map[string]*regexp.Regexp{"outside_diff": findingOutsideHeader, "minor": findingMinorHeader, "additional": findingAdditionalHeader, "duplicate": findingDuplicateHeader}

type summaryFallback struct {
	d                                  *findingDecoder
	review                             HostedReview
	lines                              []findingLine
	kind, severity, path               string
	group                              string // count key of the current file group
	groupLine                          int    // its heading
	declared, decoded                  map[string]int
	previous, listed, block            int    // previous marker; this item's <li> and first <details>
	pending                            int    // range line of an unmarked grouped item
	pendingSeverity                    string // the heading severity above that item
	actionableLayout, actionableItem   bool
	actionableExpected, actionableSeen int
	actionableDepth                    int
}

func (d *findingDecoder) markedSummary(review HostedReview) {
	lines, sound := findingLines(review.Body)
	if !sound {
		d.fail("finding_format_unsupported") // text after an open block is unread
	}
	f := summaryFallback{d: d, review: review, lines: lines, kind: "additional", declared: map[string]int{}, decoded: map[string]int{}, previous: -1, listed: -1, block: -1, pending: -1}
	for i, l := range lines {
		// Additional category bodies are HTML blockquotes. Markdown quoted
		// examples may remain detail of an actual item, not new boundaries.
		if l.quote != 0 && f.kind == "additional" {
			continue
		}
		// The line reader hides a fingerprint that follows a closing tag.
		if l.hidden && !l.code && strings.HasPrefix(l.text, "</") && fallbackMarker.MatchString(l.text) {
			f.marker(i)
			continue
		}
		if l.hidden {
			if !l.code && l.quote == 0 {
				if l.text == hostedActionableLayoutMarker {
					f.actionableLayout = true
				}
				if f.actionableExpected > 0 && fallbackActionableInline.MatchString(l.text) {
					if f.actionableDepth != 1 {
						d.fail("finding_format_unsupported")
					} else {
						f.actionableSeen++
					}
				}
			}
			// A marker inside an HTML comment line is not an example: it is a
			// finding this reading cannot place, so it must not be dropped.
			if !l.code && strings.Contains(l.text, "cr-comment") {
				d.fail("finding_fingerprint_invalid")
			}
			continue
		}
		if hasFindingMarker(l.text) {
			f.marker(i)
			continue
		}
		f.heading(i)
		switch {
		case l.quote == 0 && l.text == "<ol>" && f.actionableExpected > 0:
			if f.actionableDepth > 0 && !f.actionableItem {
				d.fail("finding_format_unsupported")
			}
			f.actionableDepth++
		case l.quote == 0 && l.text == "</ol>" && f.actionableExpected > 0:
			if f.actionableDepth == 0 {
				d.fail("finding_format_unsupported")
			} else {
				f.actionableDepth--
				if f.actionableDepth == 0 {
					f.closeActionableGroup()
				}
			}
		case strings.HasPrefix(l.text, "<li>") && f.listed < 0:
			f.listed = i
			f.actionableItem = l.quote == 0 && f.actionableExpected > 0 && strings.HasPrefix(l.text, "<li><div>")
		case (l.text == "<details>" || f.actionableLayout && l.quote == 0 && l.text == "<details open>") && f.block < 0:
			f.block = i
		case f.path != "" && findingRange.MatchString(l.text):
			f.flush(i - 1)
			f.pending, f.pendingSeverity = i, f.severity
		}
	}
	if f.actionableExpected > 0 || f.actionableDepth != 0 {
		d.fail("finding_format_unsupported")
	}
	f.flush(len(lines) - 1)
	for key, n := range f.declared {
		if f.decoded[key] != n {
			d.fail("finding_count_mismatch")
		}
	}
}

func (f *summaryFallback) closeActionableGroup() {
	if f.actionableItem || f.actionableExpected != f.actionableSeen {
		f.d.fail("finding_count_mismatch")
	}
	f.actionableExpected, f.actionableSeen = 0, 0
}

// heading applies category, severity and file-group hints from one line.
func (f *summaryFallback) heading(i int) {
	text := f.lines[i].text
	if m := fallbackOutsideTheDiff.FindStringSubmatch(text); m != nil && f.actionableLayout && f.lines[i].quote == 0 {
		n, _ := strconv.Atoi(m[1])
		f.declared["outside_diff"] += n
	}
	if m := fallbackCompactAdditional.FindStringSubmatch(text); m != nil && f.actionableLayout && f.lines[i].quote == 0 {
		n, _ := strconv.Atoi(m[1])
		f.declared["additional"] += n
	}
	for category, header := range fallbackCounts {
		if m := header.FindStringSubmatch(text); m != nil {
			n, _ := strconv.Atoi(m[1])
			f.declared[category] += n
		}
	}
	summary := strings.HasPrefix(text, "<summary>")
	if !summary && !strings.HasPrefix(text, "#") && !(strings.HasPrefix(text, "**") && strings.HasSuffix(text, "**")) {
		return
	}
	label := strings.ToLower(fallbackTag.ReplaceAllString(text, ""))
	kind := ""
	switch {
	case strings.Contains(label, "outside diff") || strings.Contains(text, `alt="Outside diff"`) || fallbackOutsideTheDiff.MatchString(text):
		kind = "outside_diff"
	case strings.Contains(label, "duplicate comments") || strings.Contains(text, `alt="Duplicate"`):
		kind = "duplicate"
	case strings.Contains(label, "minor comments"):
		kind = "minor"
	case strings.Contains(label, "additional comments") || strings.Contains(text, `alt="Additional comments"`):
		kind = "additional"
	}
	if kind != "" && !summary && strings.HasPrefix(text, "#") && f.pending >= 0 && f.group != "" && !f.closed(f.groupLine, i) {
		// A subheading in a still-open grouped item is detail, not a
		// new group. Count declarations above retain their own checks.
		return
	}
	if kind != "" {
		f.flush(i - 1)
		f.kind, f.severity, f.path, f.group = kind, "", "", ""
		if f.actionableLayout && f.lines[i].quote == 0 && hostedListedGroup.MatchString(text) {
			// Items of a group nobody recognised above belong to that group.
			f.previous, f.listed, f.block = i, -1, -1
		}
	}
	if !summary || kind != "" {
		return
	}
	if m := fallbackBadge.FindStringSubmatch(text); m != nil {
		if severity := findingSeverity(m[1]); severity != "" {
			f.severity = severity
			if group := fallbackActionableGroup.FindStringSubmatch(text); group != nil && f.actionableLayout && f.lines[i].quote == 0 {
				if f.actionableExpected > 0 {
					f.d.fail("finding_format_unsupported")
				}
				count, ok := findingCount(group[1])
				if !ok {
					f.d.fail("finding_inventory_limit")
				}
				f.actionableExpected = count
			}
			return
		}
	}
	path, count := "", ""
	if m := findingGroupHeader.FindStringSubmatch(text); m != nil && f.kind == "duplicate" {
		path, count = m[1], m[2]
		if !validRepoPath(path) {
			f.d.fail("finding_location_invalid")
			return
		}
	} else if m := findingAdditionalGroup.FindStringSubmatch(text); m != nil {
		path, count = m[1], m[4]
	} else if m := findingMinorGroup.FindStringSubmatch(text); m != nil {
		path, count = m[1], m[2]
	}
	if path != "" && validRepoPath(path) {
		f.flush(i - 1)
		if f.kind != "duplicate" && f.group != "" && f.decoded[f.group] == 0 && !f.closed(f.groupLine, i) {
			// A group whose first content is another group was a wrapper
			// heading, not a file.
			delete(f.declared, f.group)
		}
		n, ok := findingCount(count)
		if !ok {
			f.d.fail("finding_count_mismatch")
			return
		}
		f.path, f.group, f.groupLine = path, fmt.Sprintf("file %d", i), i
		f.declared[f.group] += n
	}
}

// closed reports whether the block under a heading ended before a later line.
func (f *summaryFallback) closed(heading, before int) bool {
	start := heading
	if !strings.Contains(f.lines[start].text, "<details") {
		for start--; start >= 0 && f.lines[start].text == ""; start-- {
		}
	}
	if start < 0 || !strings.HasPrefix(f.lines[start].text, "<details") {
		return false
	}
	end, ok := findingBlock(f.lines, start, f.lines[start].quote)
	return ok && end < before
}

func (f *summaryFallback) marker(i int) {
	if f.actionableExpected > 0 && f.actionableDepth != 1 {
		f.d.fail("finding_format_unsupported")
		return
	}
	l := f.lines[i]
	from := f.previous + 1
	if f.pending >= 0 {
		from = f.pending
	}
	f.previous = i
	listed, block, rangeLine := f.listed, f.block, f.pending
	f.listed, f.block, f.pending = -1, -1, -1
	m := fallbackMarker.FindStringSubmatch(l.text)
	if m == nil {
		f.d.fail("finding_fingerprint_invalid")
		return
	}
	if rangeLine < 0 {
		for j := from; j < i; j++ {
			if !f.lines[j].hidden && findingRange.MatchString(f.lines[j].text) {
				rangeLine = j
				break
			}
		}
	}
	// The item is its list entry, else everything after the previous marker
	// from its first block or its range line.
	first := from
	switch {
	case listed >= 0:
		first = listed
	case block >= 0 && (rangeLine < 0 || block < rangeLine):
		first = block
	case rangeLine >= 0:
		first = rangeLine
	}
	f.emit(first, i, rangeLine, m[1])
}

// findingProse is the text a reader sees outside code examples. An example or
// a hidden comment may name a location that is not the finding's own.
func findingProse(lines []findingLine) string {
	var out strings.Builder
	for _, l := range lines {
		if !l.code {
			out.WriteString(l.countText)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// flush closes an unmarked grouped item that ends at line last.
func (f *summaryFallback) flush(last int) {
	if f.pending < 0 {
		return
	}
	first := f.pending
	f.pending, f.listed, f.block = -1, -1, -1
	f.previous = last
	// The heading that ended the item may already have set the next severity.
	severity := f.severity
	f.severity = f.pendingSeverity
	// Match the strict Additional reader's detail span. The group
	// wrappers and publication footer are outside the item's identity.
	if f.kind == "additional" {
		for i := first + 1; i <= last; i++ {
			l := f.lines[i]
			if l.hidden || l.quote != f.lines[first].quote {
				continue
			}
			if l.text == "<details>" || l.text == "<details open>" {
				if end, ok := findingBlock(f.lines, i, l.quote); ok {
					i = end
					continue
				}
			}
			if l.text == "</dd>" || l.text == "</dl>" || strings.HasPrefix(l.text, "</blockquote>") || l.text == "</details>" {
				last = i - 1
				break
			}
		}
	}
	f.emit(first, last, first, "")
	f.severity = severity
}

func (f *summaryFallback) emit(first, last, rangeLine int, fingerprint string) {
	body := f.review.Body
	for last > first && f.lines[last].text == "" {
		last--
	}
	start, end := f.lines[first].start, f.lines[last].end
	text := body[start:end]
	finding := HostedFinding{Kind: f.kind, ReviewID: f.review.ID, Severity: f.severity, Title: f.title(first, last)}
	// A fingerprinted item embedded in an actionable severity list is a
	// review-body finding. It does not count toward the separate, optional
	// Additional comments category even when it lacks an Outside diff badge.
	if f.actionableItem && strings.HasPrefix(f.lines[first].text, "<li><div>") {
		finding.Kind = "outside_diff"
		f.actionableItem = false
		f.actionableSeen++
	}
	if finding.Severity == "" && finding.Kind == "outside_diff" {
		// The quoted item puts Markdown metadata immediately below its
		// location, before the title and any nested examples.
		for i := first; i < last; i++ {
			l, next := f.lines[i], f.lines[i+1]
			if l.hidden || l.quote != 1 {
				continue
			}
			if strings.HasPrefix(l.text, "<summary>") && findingKnownNested(l.text) {
				break
			}
			if !findingPathLocation.MatchString(l.text) {
				continue
			}
			var fields findingFields
			if !next.hidden && next.quote == l.quote {
				if _, explicit := fields.metadata(next.text); explicit && !fields.severityConflict {
					finding.Severity = fields.severity
				}
			}
			break
		}
	}
	if finding.Severity == "" {
		// A compact item names its severity in its location line.
		if m := fallbackItemSeverity.FindStringSubmatch(text); m != nil {
			finding.Severity = findingSeverity(m[1])
		}
	}
	var loc []string
	if f.path != "" && rangeLine >= 0 {
		// Grouped items carry only "`first-last`: ..." under a file heading.
		// Their text may name other places.
		r := findingRange.FindStringSubmatch(f.lines[rangeLine].text)
		loc = []string{"", f.path, r[1], r[2]}
		if severity := findingSeverity(strings.Trim(strings.SplitN(r[3], " · ", 2)[0], "*")); severity != "" {
			finding.Severity = severity
		}
	} else {
		stated := findingProse(f.lines[first : last+1])
		if loc = fallbackHTMLLocation.FindStringSubmatch(stated); loc == nil {
			loc = fallbackTickLocation.FindStringSubmatch(stated)
		} else {
			// Only the first actual location line can state the item's own
			// severity. Retain the higher severity if it conflicts with a
			// heading, rather than lowering the severity on ambiguous prose.
			for j := first; j <= last; j++ {
				l := f.lines[j]
				if l.hidden || !fallbackHTMLLocation.MatchString(l.text) {
					continue
				}
				if m := fallbackItemSeverity.FindStringSubmatch(l.text); m != nil {
					finding.Severity = rawHigherSeverity(finding.Severity, findingSeverity(m[1]))
				}
				break
			}
		}
	}
	if loc != nil {
		path := loc[1]
		var err error
		// Group headings are repository filenames, not URL components.
		if f.path == "" || rangeLine < 0 {
			path, err = url.PathUnescape(path)
		}
		if err == nil && validRepoPath(path) {
			if a, b, ok := findingLocation(loc[2], loc[3]); ok {
				finding.Path, finding.StartLine, finding.EndLine = path, a, b
			}
		}
	}
	if finding.Path == "" {
		f.d.fail("finding_location_invalid")
		return
	}
	if fingerprint == "" {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s:%d:%d:%s", finding.Kind, f.review.ID, finding.Path, *finding.StartLine, *finding.EndLine, text)))
		fingerprint = hex.EncodeToString(digest[:12])
	}
	finding.Fingerprint = fingerprint
	if f.d.outsideSource != nil && finding.Kind == "outside_diff" {
		f.d.outsideSource[fingerprint] = text
	}
	f.decoded[finding.Kind]++
	if f.group != "" {
		f.decoded[f.group]++
	}
	f.d.record(body, start, end, finding)
}

// title is the item's first whole-line bold text, else its first <strong>,
// else its first sentence. A compact item's location line also bolds the
// category and severity, which are never the title; CodeRabbit omits the title
// of some items altogether (FireMUD #3597, 22 Dec 2026).
func (f *summaryFallback) title(first, last int) string {
	for j := first; j <= last; j++ {
		if l := f.lines[j]; !l.hidden {
			if m := findingTitle.FindStringSubmatch(l.text); m != nil && findingSeverity(m[1]) == "" {
				return m[1]
			}
		}
	}
	for j := first; j <= last; j++ {
		if l := f.lines[j]; !l.hidden && !fallbackItemLocation(l.text) {
			if m := fallbackStrong.FindStringSubmatch(l.text); m != nil {
				if title := strings.TrimSpace(html.UnescapeString(fallbackTag.ReplaceAllString(m[1], ""))); title != "" && title != fallbackUnverified && findingSeverity(title) == "" {
					return title
				}
			}
		}
	}
	located := false
	for j := first; j <= last; j++ {
		switch l := f.lines[j]; {
		case l.hidden:
		case fallbackItemLocation(l.text):
			located = true
		case located && strings.HasPrefix(l.text, "<div>") && !strings.Contains(l.text, fallbackUnverified):
			return fallbackSentence(html.UnescapeString(fallbackTag.ReplaceAllString(l.text, "")))
		}
	}
	return ""
}

// fallbackUnverified heads CodeRabbit's caveat on an item it could not settle.
const fallbackUnverified = "Unverified finding"

func fallbackItemLocation(text string) bool {
	return fallbackHTMLLocation.MatchString(text) && fallbackItemSeverity.MatchString(text)
}

// fallbackSentence is text's first sentence, shortened to a readable title.
func fallbackSentence(text string) string {
	text = strings.TrimSpace(text)
	if end := strings.Index(text, ". "); end >= 0 {
		text = text[:end+1]
	}
	if short, cut := shortTitle(text, 200, maxHostedTitleBytes); cut {
		// The ellipsis counts towards the 200 characters here.
		runes := []rune(short)
		text = strings.TrimSpace(string(runes[:min(len(runes), 199)])) + "…"
	}
	return text
}
