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
// limit also says findings may be missing, so the operators are alerted and the
// merge is held until an agent has compared the review with the import.
const HostedLayoutUnrecognised = "Layout not recognised: "

// rawCountedHeading heads a list under any name, such as "### Outside the diff
// (2)", "### 🏛️ Architecture findings (3)" and "### Additional findings (1)".
var rawCountedHeading = regexp.MustCompile(`^### (?:[^\w\s]+ )*[A-Z][^()]* \(([1-9][0-9]{0,2})\)$`)

var rawInlineCount = regexp.MustCompile(`^\*\*([1-9][0-9]{0,2}) actionable comments? inline\*\*`)

var rawMarkerFingerprint = regexp.MustCompile(`<!--\s*cr-comment:v[0-9]+:([a-f0-9]{24})\s*-->`)

type rawFinding struct {
	text, fingerprint string
	review, comment   int64
	root              *ReviewComment
	severity          string
}

// recoverUnread imports what the decoders left out and reports whether the
// review's lists now declare as many findings as are held. That is no proof:
// a list in an unknown layout is not counted. It never releases a merge.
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
		d.addCoverageLimit(fmt.Sprintf(HostedLayoutUnrecognised+"FireController imported the raw text of %d %s in this CodeRabbit review. "+HostedFindingsMissing, added, noun))
	}
	listed, ok := hostedListedFindings(publication)
	return ok && listed == d.batchFindings(publication)
}

func (d *findingDecoder) batchFindings(publication HostedPublication) int {
	batches, held := map[int64]bool{}, 0
	for _, batch := range publication.Batches {
		batches[batch.ID] = true
	}
	summaryOnly := hostedSummaryOnlyArchitecture(publication)
	for _, f := range d.inventory.Findings {
		if batches[f.ReviewID] && !isSummaryOnlyArchitecture(f, summaryOnly) {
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
	level, list := 0, 0 // Open collapsed blocks: now, and at the list's heading.
	// Other severities stated since the list's heading: those still in force,
	// by the block they stand in, and the highest one since the last item.
	var marks []rawMark
	own := ""
	for i, l := range lines {
		if l.code {
			continue
		}
		if sections && !l.hidden && l.quote == 0 {
			for _, tag := range rawBlockTag.FindAllString(findingPreStructuralText(l.text), -1) {
				if tag != "</details" {
					level++
				} else {
					if level--; level < list {
						severity, list = "", level
					}
					marks = slices.DeleteFunc(marks, func(m rawMark) bool { return m.level > level })
				}
			}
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
			case depth == 0 && hostedAnyListedCount(l) > 0:
				first, severity, depth, list = i+1, rawHighestSeverity(l.text), 0, level
				marks, own = nil, ""
			case depth == 0 && (strings.HasPrefix(l.text, "#") || strings.Contains(l.text, "<summary>") && rawHighestSeverity(l.text) != "" && (severity == "" || level <= list)):
				// A heading without a known count still ends the list above it.
				severity, list = rawHighestSeverity(l.text), level
				marks, own = nil, ""
				if first == i && rawHeading.MatchString(l.text) {
					first = i + 1
				}
			case first == i && (rawClosing.MatchString(l.text) || rawHeading.MatchString(l.text)):
				first = i + 1
			}
		}
		if marked := rawMarkSeverity(l); sections && marked != "" {
			marks = append(marks, rawMark{marked, level})
			own = rawHigherSeverity(own, marked)
		}
		if !hasFindingMarker(l.text) {
			if closed {
				first, own = i+1, "" // An item without a fingerprint is not the next one's text.
			}
			continue
		}
		fingerprint := ""
		if m := rawMarkerFingerprint.FindStringSubmatch(l.text); m != nil {
			fingerprint = m[1]
		}
		from, stated := first, rawHigherSeverity(severity, own)
		for _, m := range marks {
			stated = rawHigherSeverity(stated, m.severity)
		}
		first, own = i+1, ""
		if fingerprint != "" && (d.seen[fingerprint] || d.holdsMarker(fingerprint)) {
			continue
		}
		// A skipped heading can leave an empty or reversed source span. Do
		// not invent an ownership boundary for the unread fingerprint.
		if from > i {
			d.fail("finding_format_unsupported")
			d.addCoverageLimit("FireController could not determine the source range of an unread finding. " + HostedFindingsMissing)
			continue
		}
		raws = append(raws, rawFinding{text: rawText(body, lines, from, i), fingerprint: fingerprint, severity: stated})
	}
	return raws
}

// rawMark is a severity stated below a list's heading, inside this many open
// blocks. The items after it are at least that severe: a list whose end the
// reader missed never lowers the next section's items.
type rawMark struct {
	severity string
	level    int
}

// rawMarkSeverity reads a line that labels what follows: a block's summary, or
// a line that holds nothing but a severity, as words or as a badge.
func rawMarkSeverity(l findingLine) string {
	if l.hidden {
		return ""
	}
	if !strings.Contains(l.text, "<summary>") && !rawMarkOnly.MatchString(rawPlain(l.text)) {
		return ""
	}
	return rawHighestSeverity(l.text)
}

func rawHigherSeverity(a, b string) string {
	if rawSeverityRank[b] > rawSeverityRank[a] {
		return b
	}
	return a
}

// unreadListed returns the unmarked items of listed groups that link to no
// inline comment and, when no architecture row was read, each block that titles
// its one architecture finding. A group whose items cannot be counted out
// gives none.
func (d *findingDecoder) unreadListed(review HostedReview) []rawFinding {
	if !strings.Contains(review.Body, hostedActionableLayoutMarker) {
		return nil
	}
	lines, _ := findingLines(review.Body)
	raws := []rawFinding{}
	// A body's architecture rows are read all together or not at all.
	summaryOnly := hostedSummaryOnlyArchitecture(d.inventory.Publication)
	architectureRead := slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool {
		return f.ReviewID == review.ID && f.Kind == architectureFindingKind && !isSummaryOnlyArchitecture(f, summaryOnly)
	})
	for i := 1; i < len(lines); i++ {
		m := hostedListedGroup.FindStringSubmatch(lines[i].text)
		declared := hostedListedCount(lines[i])
		if declared == 0 || lines[i].hidden || lines[i-1].text != "<details>" || m == nil && architectureRead {
			continue
		}
		end, ok := findingBlock(lines, i-1, 0)
		if !ok {
			continue
		}
		var items []string
		if m == nil {
			items = []string{rawText(review.Body, lines, i-1, end)}
		} else {
			items = rawItems(review.Body, lines, i+1, end)
		}
		if len(items) != declared {
			continue
		}
		severity := rawHighestSeverity(lines[i].text)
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

// holdsText reports an item whose retained source detail is already present.
// A similar title is not evidence that two items have the same identity.
func (d *findingDecoder) holdsText(review int64, item string) bool {
	text := strings.TrimSpace(item)
	return text != "" && slices.ContainsFunc(d.inventory.Findings, func(f HostedFinding) bool {
		return f.ReviewID == review && strings.TrimSpace(f.Detail) == text
	})
}

// rawItems splits a group into its outermost list items or, when it has none,
// its own collapsed blocks. Text outside them belongs to an item it cannot
// tell apart, so such a group gives none.
func rawItems(body string, lines []findingLine, start, end int) []string {
	items, depth, from := []string{}, 0, -1
	listed := slices.ContainsFunc(lines[start:end], func(l findingLine) bool {
		return !l.code && l.quote == 0 && rawListTag.MatchString(findingPreStructuralText(l.text))
	})
	for i := start; i < end; i++ {
		l := lines[i]
		if l.quote != 0 {
			continue // Quoted examples remain detail only, not raw list items.
		}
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
		structural := findingPreStructuralText(l.text)
		tags := rawListTag.FindAllString(structural, -1)
		// Multiple complete siblings on one source line need individual
		// byte spans, not the same whole-line text for each finding.
		if depth == 0 && len(tags) > 2 {
			positions := rawListTag.FindAllStringIndex(structural, -1)
			var spans [][2]int
			level, first := 0, -1
			for _, pos := range positions {
				if structural[pos[0]:pos[1]] != "</li>" {
					if level == 0 {
						first = pos[0]
					}
					level++
				} else {
					level--
					if level == 0 && first >= 0 {
						spans = append(spans, [2]int{first, pos[1]})
					}
				}
			}
			if len(spans) > 1 {
				if level != 0 || structural != l.text {
					return nil // No exact mapping; retain the existing unread hold.
				}
				raw := body[l.start:l.end]
				offset := strings.Index(raw, l.text)
				if offset < 0 {
					return nil
				}
				// Every byte outside these exact item spans must be an
				// already-supported structural separator or wrapper.
				unconsumedFrom := 0
				for _, span := range spans {
					if !rawClosing.MatchString(structural[unconsumedFrom:span[0]]) {
						return nil
					}
					unconsumedFrom = span[1]
				}
				if !rawClosing.MatchString(structural[unconsumedFrom:]) {
					return nil
				}
				for _, span := range spans {
					items = append(items, raw[offset+span[0]:offset+span[1]])
				}
				continue
			}
		}
		if depth == 0 && len(tags) == 0 && !l.hidden && !rawClosing.MatchString(l.text) {
			return nil
		}
		closedItem := false
		for _, tag := range tags {
			if tag != "</li>" {
				if depth == 0 {
					if closedItem {
						// This line belongs to two items and the whole-line
						// scanner cannot give either an exact source span.
						return nil
					}
					from = i
				}
				depth++
			} else if depth--; depth == 0 && from >= 0 {
				items = append(items, rawText(body, lines, from, i))
				from = -1
				closedItem = true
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
var rawBlockTag = regexp.MustCompile(`</?details\b`)
var rawBoldSeverity = regexp.MustCompile(`(?:\*\*|<strong>)[^*<>]{0,8}\b(?:Critical|Major|Minor|Trivial)\b`)
var rawSeverityWord = regexp.MustCompile(`\b(?:Critical|Major|Minor|Trivial)\b`)
var rawMarkOnly = regexp.MustCompile(`^(?i:[^\pL]|\b(?:critical|major|minor|trivial|severity|findings?|issues?|comments?|items?)\b)*$`)
var rawSeverityRank = map[string]int{"info": 1, "low": 2, "high": 3}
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
// When the text also marks a higher one, that one counts.
func rawTextSeverity(text string, lines []findingLine) string {
	stated := rawStatedOwnSeverity(text, lines)
	if stated == "" {
		return ""
	}
	for _, l := range lines {
		if l.hidden {
			continue
		}
		stated = rawHigherSeverity(stated, rawHighestSeverity(strings.Join(rawBoldSeverity.FindAllString(l.text, -1), " ")))
		stated = rawHigherSeverity(stated, rawMarkSeverity(l))
	}
	return stated
}

func rawStatedOwnSeverity(text string, lines []findingLine) string {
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

// rawHighestSeverity is the highest severity a text names, as a badge or in words.
func rawHighestSeverity(text string) string {
	highest := ""
	for _, word := range rawSeverityWord.FindAllString(text, -1) {
		if severity := findingSeverity(word); rawSeverityRank[severity] > rawSeverityRank[highest] {
			highest = severity
		}
	}
	return highest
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
	named := summaryFallback{}
	var stated strings.Builder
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
			stated.WriteString(l.text)
			stated.WriteByte('\n')
		}
	}
	title := strings.TrimSpace(named.title(0, len(named.lines)-1))
	if title == "" {
		title = fallbackSentence(rawPlain(stated.String()))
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
		loc := fallbackHTMLLocation.FindStringSubmatch(findingProse(lines))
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
