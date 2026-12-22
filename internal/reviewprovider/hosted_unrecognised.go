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
	listed, ok := hostedListedFindings(publication)
	if !ok || listed != d.batchFindings(publication) {
		return false
	}
	// A fingerprint nobody placed, such as one in an earlier batch's review, is
	// still a missing finding whatever the list says.
	for _, review := range publication.EligibleReviews {
		if len(d.unreadMarked(review)) > 0 {
			return false
		}
	}
	return true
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
			if l.hidden {
				continue
			}
			listed += hostedListedCount(l)
			if m := fallbackOutsideTheDiff.FindStringSubmatch(l.text); m != nil && l.quote == 0 {
				n, _ := strconv.Atoi(m[1])
				listed += n
			}
			for _, header := range fallbackCounts {
				if m := header.FindStringSubmatch(l.text); m != nil {
					n, _ := strconv.Atoi(m[1])
					listed += n
				}
			}
		}
	}
	return listed, known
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
	raws = slices.DeleteFunc(raws, func(raw rawFinding) bool { return d.holdsText(review.ID, raw.text) })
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
	severity := ""
	for i, l := range lines {
		if l.code {
			continue
		}
		if sections && !l.hidden && l.quote == 0 {
			// Only what stands before the item's own text is skipped, so a
			// list or heading inside a finding never cuts off its beginning.
			switch {
			case hostedListedGroup.MatchString(l.text):
				first, severity = i+1, rawBadgeSeverity(l.text)
			case first == i && (rawClosing.MatchString(l.text) || rawHeading.MatchString(l.text)):
				first = i + 1
			}
		}
		if !hasFindingMarker(l.text) {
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
// its own collapsed blocks.
func rawItems(body string, lines []findingLine, start, end int) []string {
	items, depth, from := []string{}, 0, -1
	for i := start; i < end; i++ {
		if lines[i].code {
			continue
		}
		text := findingPreStructuralText(lines[i].text)
		for _, tag := range rawListTag.FindAllString(text, -1) {
			if tag == "<li>" {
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
	if len(items) > 0 {
		return items
	}
	for i := start; i < end; i++ {
		if lines[i].hidden || !strings.HasPrefix(lines[i].text, "<details") {
			continue
		}
		last, ok := findingBlock(lines, i, lines[i].quote)
		if !ok {
			return nil
		}
		items = append(items, rawText(body, lines, i, last))
		i = last
	}
	return items
}

// rawFacts is an item's line of location, category and severity, whose bold
// parts are no title.
var rawFacts = regexp.MustCompile(`^.* · (?:<strong>|\*\*).*$`)
var rawStatedSeverity = regexp.MustCompile(`\b(Critical|Major|Minor|Trivial)(?:\*\*|</strong>) · `)
var rawListTag = regexp.MustCompile(`</?li>`)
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
	for _, l := range lines {
		if !l.hidden && !rawFacts.MatchString(l.text) && !strings.Contains(l.text, fallbackUnverified) {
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
	if severity := HostedDisplaySeverity(raw.text[:min(len(raw.text), 4096)]); severity != "unknown" {
		f.Severity = severity
	} else if m := rawStatedSeverity.FindStringSubmatch(raw.text); m != nil {
		f.Severity = findingSeverity(m[1])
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
