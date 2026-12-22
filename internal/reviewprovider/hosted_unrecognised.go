package reviewprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A listed finding the reader cannot make sense of is imported as its raw
// text, marked "Layout not recognised", so an agent can decide it like any
// other. It is identified by CodeRabbit's own fingerprint when it carries one.
//
// This only fills gaps: it runs after the decoders reported one, it never
// replaces or repeats a finding they read, and it guesses nothing. A severity
// or location is kept only where the text states it in a known form.

// HostedUnrecognisedKind marks a review-body or inline finding imported as raw text.
const HostedUnrecognisedKind = "unrecognised"

// HostedLayoutUnrecognised opens the coverage limit of such an import. The
// operators are alerted, because the reader needs a fix; the merge waits only
// for a decision on the findings themselves.
const HostedLayoutUnrecognised = "Layout not recognised: "

// rawAnyMarker finds fingerprints wherever they stand, code and quotes included.
var rawAnyMarker = regexp.MustCompile(`<!--[^>\n]*cr-comment[^>\n]*(?:>|$|\n)`)

// rawCountedHeading heads a list under any name, such as "### Outside the diff
// (2)", "### Architecture review (3)" and "### Additional findings (1)".
var rawCountedHeading = regexp.MustCompile(`^### [A-Z][^()]* \(([1-9][0-9]{0,2})\)$`)

var rawInlineCount = regexp.MustCompile(`^\*\*([1-9][0-9]{0,2}) actionable comments? inline\*\*`)

// rawBadgeHeading is a collapsed block headed by a severity or category badge.
var rawBadgeHeading = regexp.MustCompile(`^<summary>.*review-finding-badges.*</summary>`)
var rawMarkerFingerprint = regexp.MustCompile(`<!--\s*cr-comment:v[0-9]+:([a-f0-9]{24})\s*-->`)

type rawFinding struct {
	text, fingerprint string
	review, comment   int64
	root              *ReviewComment
	severity          string
}

// recoverUnread imports what the decoders left out and reports whether every
// finding the review lists is now held.
func (d *findingDecoder) recoverUnread(publication HostedPublication) bool {
	var raws []rawFinding
	for i := range publication.Roots {
		raws = append(raws, d.unreadInline(&publication.Roots[i])...)
	}
	for _, batch := range publication.Batches {
		raws = append(raws, d.unreadMarked(batch)...)
	}
	added := 0
	add := func(raw rawFinding) {
		if d.recordRaw(raw) {
			added++
		}
	}
	for _, raw := range raws {
		add(raw)
	}
	// Items without a fingerprint can only be told apart from the ones already
	// read by the count: more candidates than gaps means some were read.
	if listed, ok := hostedListedFindings(publication); ok {
		unmarked := []rawFinding{}
		for _, batch := range publication.Batches {
			unmarked = append(unmarked, d.unreadListed(batch)...)
		}
		if missing := listed - d.batchFindings(publication); len(unmarked) <= missing {
			for _, raw := range unmarked {
				add(raw)
			}
		}
	}
	if added > 0 {
		noun := "findings"
		if added == 1 {
			noun = "finding"
		}
		d.addCoverageLimit(fmt.Sprintf(HostedLayoutUnrecognised+"FireController imported the raw text of %d %s in this CodeRabbit review.", added, noun))
	}
	return d.holdsEverything(publication)
}

// holdsEverything reports that nothing in the review can be missing from the
// import. It decides whether the merge is released, so any doubt is a no: the
// counts must agree, body and inline findings apart, so that one kind never
// makes up for the other, and every fingerprint must be a finding's own.
func (d *findingDecoder) holdsEverything(publication HostedPublication) bool {
	listed, ok := hostedListedFindings(publication)
	if !ok || listed != d.batchFindings(publication) || hostedListedMissing(*d.inventory) > 0 {
		return false
	}
	held := map[string]bool{}
	for _, f := range d.inventory.Findings {
		held[f.Fingerprint] = true
	}
	holds := func(body string) bool {
		return !slices.ContainsFunc(rawAnyMarker.FindAllString(body, -1), func(marker string) bool {
			m := rawMarkerFingerprint.FindStringSubmatch(marker)
			return m == nil || !held[m[1]]
		})
	}
	for _, root := range publication.Roots {
		// A comment without a fingerprint may be a remark and no finding.
		if !rawAnyMarker.MatchString(root.Body) || !holds(root.Body) {
			return false
		}
	}
	for _, review := range publication.EligibleReviews {
		if !holds(review.Body) {
			return false
		}
	}
	for _, batch := range publication.Batches {
		lines, sound := findingLines(batch.Body)
		if !sound || !holds(batch.Body) {
			return false
		}
		for _, l := range lines {
			if !l.hidden && l.quote == 0 && rawBadgeHeading.MatchString(l.text) && hostedAnyListedCount(l) == 0 && !d.holdsLine(batch.ID, l.text) {
				return false // A list whose heading gives no known count.
			}
		}
	}
	return true
}

func (d *findingDecoder) holdsLine(review int64, line string) bool {
	return slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool { return f.ReviewID == review && strings.Contains(f.Detail, line) })
}

func (d *findingDecoder) batchFindings(publication HostedPublication) int {
	batches, held := map[int64]bool{}, 0
	for _, batch := range publication.Batches {
		batches[batch.ID] = true
	}
	for _, f := range d.inventory.Findings {
		if batches[f.ReviewID] {
			held++
		}
	}
	return held
}

// hostedListedFindings is the number of findings the review's own headings
// declare. It is known only for the actionable layout, which lists every one.
func hostedListedFindings(publication HostedPublication) (int, bool) {
	listed, known := 0, false
	for _, batch := range publication.Batches {
		if !strings.Contains(batch.Body, hostedActionableLayoutMarker) {
			continue
		}
		known = true
		lines, _ := findingLines(batch.Body)
		for _, l := range lines {
			if !l.hidden {
				listed += hostedAnyListedCount(l)
			}
		}
	}
	return listed, known
}

// hostedAnyListedCount is the number of findings a heading of any known list
// declares, in the current layout or an older one.
func hostedAnyListedCount(l findingLine) int {
	listed := hostedListedCount(l)
	headers := []*regexp.Regexp{}
	if l.quote == 0 {
		headers = append(headers, rawCountedHeading, rawInlineCount, fallbackActionableGroup)
	}
	for _, header := range fallbackCounts {
		headers = append(headers, header)
	}
	for _, header := range headers {
		if m := header.FindStringSubmatch(l.text); m != nil {
			n, _ := strconv.Atoi(m[1])
			listed += n
		}
	}
	return listed
}

// unreadInline returns the parts of one inline comment that became no finding.
func (d *findingDecoder) unreadInline(root *ReviewComment) []rawFinding {
	read := false
	for _, f := range d.inventory.Findings {
		read = read || f.CommentID == root.ID
	}
	raws := d.unreadMarkers(root.Body, false)
	if len(raws) == 0 && !read && strings.TrimSpace(root.Body) != "" {
		raws = []rawFinding{{text: root.Body}}
	}
	for i := range raws {
		raws[i].review, raws[i].comment, raws[i].root = root.ReviewID, root.ID, root
	}
	return raws
}

func (d *findingDecoder) unreadMarked(review HostedReview) []rawFinding {
	raws := d.unreadMarkers(review.Body, true)
	raws = slices.DeleteFunc(raws, func(raw rawFinding) bool {
		// A fingerprint of its own makes it a finding of its own.
		return raw.fingerprint == "" && d.holdsText(review.ID, raw.text)
	})
	for i := range raws {
		raws[i].review = review.ID
	}
	return raws
}

// unreadMarkers returns the text that ends at each fingerprint no finding
// holds, from the previous fingerprint or, in a review body, from its own list
// item or section.
func (d *findingDecoder) unreadMarkers(body string, sections bool) []rawFinding {
	lines, _ := findingLines(body)
	raws, first := []rawFinding{}, 0
	severity, depth := "", 0
	for i, l := range lines {
		if l.code {
			continue
		}
		closed := false // The list item that ends on this line.
		if sections && l.quote == 0 {
			for _, tag := range rawListTag.FindAllString(findingPreStructuralText(l.text), -1) {
				if tag != "</li>" {
					depth++
				} else if depth > 0 {
					depth--
					closed = depth == 0
				}
			}
		}
		if sections && !l.hidden && l.quote == 0 {
			// Only what stands before the item's own text is skipped, so a
			// list or heading inside a finding never cuts off its beginning.
			switch {
			case hostedAnyListedCount(l) > 0:
				first, severity, depth = i+1, rawBadgeSeverity(l.text), 0
			case first == i && (rawClosing.MatchString(l.text) || rawHeading.MatchString(l.text)):
				first = i + 1
			}
		}
		if !hasFindingMarker(l.text) {
			if closed {
				first = i + 1 // An item without a fingerprint is not the next one's text.
			}
			continue
		}
		fingerprint := ""
		if m := rawMarkerFingerprint.FindStringSubmatch(l.text); m != nil {
			fingerprint = m[1]
		}
		from := first
		first = i + 1
		if fingerprint != "" && (d.seen[fingerprint] || d.holdsMarker(fingerprint)) {
			continue
		}
		raws = append(raws, rawFinding{text: rawText(body, lines, from, i), fingerprint: fingerprint, severity: severity})
	}
	return raws
}

// unreadListed returns the unmarked items of listed groups that link to no
// inline comment. A group whose items cannot be counted out gives none.
func (d *findingDecoder) unreadListed(review HostedReview) []rawFinding {
	if !strings.Contains(review.Body, hostedActionableLayoutMarker) {
		return nil
	}
	lines, _ := findingLines(review.Body)
	raws := []rawFinding{}
	for i := 1; i < len(lines); i++ {
		m := hostedListedGroup.FindStringSubmatch(lines[i].text)
		if m == nil || lines[i].hidden || lines[i].quote != 0 || lines[i-1].text != "<details>" {
			continue
		}
		declared, _ := strconv.Atoi(m[1])
		end, ok := findingBlock(lines, i-1, 0)
		if !ok {
			continue
		}
		items := rawItems(review.Body, lines, i+1, end)
		if len(items) != declared {
			continue
		}
		severity := rawBadgeSeverity(lines[i].text)
		for _, item := range items {
			if strings.Contains(item, "<!-- actionable-inline:") || strings.Contains(item, "<!-- cr-comment") || d.holdsText(review.ID, item) {
				continue
			}
			raws = append(raws, rawFinding{text: item, review: review.ID, severity: severity})
		}
	}
	return raws
}

// holdsMarker reports a finding that keeps this fingerprint only in its text,
// as items without a supported marker position do.
func (d *findingDecoder) holdsMarker(fingerprint string) bool {
	return slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool { return strings.Contains(f.Detail, ":"+fingerprint+" -->") })
}

// holdsText reports a finding of this review whose title the item contains.
func (d *findingDecoder) holdsText(review int64, item string) bool {
	plain := rawPlain(item)
	return slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool {
		return f.ReviewID == review && f.Title != f.SourceKey && strings.Contains(plain, rawPlain(f.Title))
	})
}

// rawItems splits a group into its outermost list items or, when it has none,
// its own collapsed blocks. Text outside them belongs to an item it cannot
// tell apart, so such a group gives none.
func rawItems(body string, lines []findingLine, start, end int) []string {
	items, depth, from := []string{}, 0, -1
	listed := slices.ContainsFunc(lines[start:end], func(l findingLine) bool {
		return !l.code && rawListTag.MatchString(findingPreStructuralText(l.text))
	})
	for i := start; i < end; i++ {
		l := lines[i]
		if !listed {
			if l.hidden || !strings.HasPrefix(l.text, "<details") {
				if !l.hidden && !rawClosing.MatchString(l.text) {
					return nil
				}
				continue
			}
			last, ok := findingBlock(lines, i, l.quote)
			if !ok {
				return nil
			}
			items = append(items, rawText(body, lines, i, last))
			i = last
			continue
		}
		if l.code {
			continue
		}
		tags := rawListTag.FindAllString(findingPreStructuralText(l.text), -1)
		if depth == 0 && len(tags) == 0 && !l.hidden && !rawClosing.MatchString(l.text) {
			return nil
		}
		for _, tag := range tags {
			if tag != "</li>" {
				if depth == 0 {
					from = i
				}
				depth++
			} else if depth--; depth == 0 && from >= 0 {
				items = append(items, rawText(body, lines, from, i))
				from = -1
			}
		}
	}
	return items
}

// rawFacts is an item's line of location, category and severity, whose bold
// parts are no title.
var rawFacts = regexp.MustCompile(`^.* · (?:<strong>|\*\*).*$`)

// rawFactsOnly is such a line with nothing but bold parts after its first.
var rawFactsOnly = regexp.MustCompile(`^[^·]*(?: · (?:<strong>[^<>]+</strong>|\*\*[^*]+\*\*))+(?:</div>)?$`)
var rawStatedSeverity = regexp.MustCompile(`\b(Critical|Major|Minor|Trivial)(?:\*\*|</strong>)(?: · |</div>|$)`)
var rawSeverityRank = map[string]int{"info": 1, "low": 2, "high": 3, "critical": 4}
var rawListTag = regexp.MustCompile(`</li>|<li(?: [^<>]*)?>`)
var rawHeading = regexp.MustCompile(`^(?:#+ .*|\*\*Actionable comments posted.*|<summary>.*</summary>(?:<blockquote>)?)$`)
var rawClosing = regexp.MustCompile(`^(?:</?(?:details|blockquote|dl|dd|ol|ul|div)>|<br>|---|\s)*$`)

func rawText(body string, lines []findingLine, from, to int) string {
	for from < to && rawClosing.MatchString(lines[from].text) {
		from++
	}
	return strings.TrimSpace(body[lines[from].start:lines[to].end])
}

func rawBadgeSeverity(text string) string {
	if m := fallbackBadge.FindStringSubmatch(text); m != nil {
		return findingSeverity(m[1])
	}
	return ""
}

// rawTextSeverity reads a severity only from where an item states its own: its
// leading metadata or its facts line, which stands in its first three lines.
func rawTextSeverity(text string, lines []findingLine) string {
	if severity := HostedDisplaySeverity(text[:min(len(text), 4096)]); severity != "unknown" {
		return severity
	}
	visible := 0
	for _, l := range lines {
		if l.hidden || l.quote != 0 || rawClosing.MatchString(l.text) {
			continue
		}
		if strings.HasPrefix(l.text, "<summary>") {
			if severity := rawBadgeSeverity(l.text); severity != "" {
				return severity
			}
		}
		if visible++; visible > 3 {
			break
		}
		if rawFactsOnly.MatchString(l.text) {
			if m := rawStatedSeverity.FindStringSubmatch(l.text); m != nil {
				return findingSeverity(m[1])
			}
			return ""
		}
	}
	return ""
}

func rawPlain(text string) string {
	text = html.UnescapeString(fallbackTag.ReplaceAllString(rawComment.ReplaceAllString(text, ""), " "))
	return strings.Join(strings.Fields(strings.NewReplacer("**", "", "`", "").Replace(text)), " ")
}

var rawComment = regexp.MustCompile(`(?s)<!--.*?-->`)

func (d *findingDecoder) recordRaw(raw rawFinding) bool {
	plain := rawPlain(raw.text)
	if plain == "" || len(raw.text) > MaxFindingDetailBytes || len(d.inventory.Findings) >= 100 {
		return false
	}
	lines, _ := findingLines(raw.text)
	named, stated := summaryFallback{}, ""
	caveat := false
	for _, l := range lines {
		// CodeRabbit's caveat on an unverified finding is no title; it may run
		// over to the line that closes it.
		caveat = caveat || strings.Contains(l.text, fallbackUnverified)
		if caveat {
			caveat = !strings.HasSuffix(l.text, "</div>") && l.text != ""
			continue
		}
		if !l.hidden && !rawFacts.MatchString(l.text) {
			named.lines = append(named.lines, l)
			stated += l.text + "\n"
		}
	}
	title := strings.TrimSpace(named.title(0, len(named.lines)-1))
	if title == "" {
		title = fallbackSentence(rawPlain(stated))
	}
	if title == "" {
		title = fallbackSentence(plain)
	}
	title = HostedLayoutUnrecognised + title
	for len(title) > 500 {
		_, size := utf8.DecodeLastRuneInString(title)
		title = title[:len(title)-size]
	}
	f := HostedFinding{Kind: HostedUnrecognisedKind, ReviewID: raw.review, CommentID: raw.comment, Severity: raw.severity, Fingerprint: raw.fingerprint, Title: title}
	// The list's own badge is never lowered by what the text says.
	if severity := rawTextSeverity(raw.text, lines); rawSeverityRank[severity] > rawSeverityRank[f.Severity] {
		f.Severity = severity
	}
	if raw.root != nil {
		f.Path, f.Side = raw.root.Path, raw.root.Side
		f.StartLine, f.EndLine = raw.root.inlineLines()
	} else {
		loc := fallbackHTMLLocation.FindStringSubmatch(raw.text)
		for _, l := range lines {
			if m := findingPathLocation.FindStringSubmatch(l.text); m != nil && loc == nil && !l.hidden {
				loc = m
			}
		}
		if loc != nil {
			if path, err := url.PathUnescape(loc[1]); err == nil && validRepoPath(path) {
				if a, b, ok := findingLocation(loc[2], loc[3]); ok {
					f.Path, f.StartLine, f.EndLine = path, a, b
				}
			}
		}
	}
	if f.Fingerprint == "" {
		digest := sha256.Sum256(fmt.Appendf(nil, "%s:%d:%d:%s", f.Kind, f.ReviewID, f.CommentID, raw.text))
		f.Fingerprint = hex.EncodeToString(digest[:12])
	}
	if d.seen[f.Fingerprint] {
		return false
	}
	before := len(d.inventory.Findings)
	d.record(raw.text, 0, len(raw.text), f)
	return len(d.inventory.Findings) > before
}
