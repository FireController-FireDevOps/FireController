package reviewprovider

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// HostedPublicationSnapshot is one explicitly complete, repository/PR-scoped
// observation. The caller owns collection completeness and stable target scope.
type HostedPublicationSnapshot struct {
	IssueComments  []IssueComment
	Reviews        []HostedReview
	ReviewComments []ReviewComment
	Complete       bool
	ObservedAt     time.Time
}

// HostedPublication identifies publication batches and their attached root
// inventory only. Even State="attributed" grants no review coverage, finding
// extraction/adjudication, allowance, readiness or merge credit. Bodies remain
// verbatim, including markers and unclassified summary/outside-diff evidence.
type HostedPublication struct {
	State             string
	Reason            string
	Trigger           HostedTriggerRecovery
	PublicationID     string
	ProviderAttemptID string
	Batches           []HostedReview
	Roots             []ReviewComment
	EligibleReviews   []HostedReview
	FinishedAt        time.Time
	StandingZero      *HostedStandingZero
	SubmittedReview   *HostedSubmittedReview
	// CommandFinished is strictly attributed finish evidence with no inventory or coverage.
	CommandFinished          bool `json:"-"`
	finishedWithoutInventory bool
	ReviewInfoSummary        *HostedArchitectureSummary `json:"-"`
	// preMergeReviewed is a check-only review that listed the files it reviewed.
	preMergeReviewed   bool
	markedWithoutRoots bool
	// Warnings name redundant facts (counts, lists) that disagreed with the
	// roots bound to the review by ID. The roots still count; the card shows these.
	Warnings []string `json:"-"`
	lenient  bool
	// unconfirmed: no inline comment or count proves the inventory; the
	// review's own list must (decodeHostedFindings).
	unconfirmed bool
}

const publicationUUID = `[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`

var publicationMarker = regexp.MustCompile(`^<!-- coderabbit-review-publication v1 publication=(` + publicationUUID + `) attempt=(` + publicationUUID + `) batch=([1-9][0-9]{0,2})/([1-9][0-9]{0,2}) -->$`)

// CodeRabbit writes the count as "posted: N" or, since December 2026, "posted (N)".
var publicationActionable = regexp.MustCompile(`^Actionable comments posted(?:: (0|[1-9][0-9]{0,2})| \((0|[1-9][0-9]{0,2})\))$`)
var publicationHeadingMark = regexp.MustCompile(`^#{1,6}[ \t]+`)

// publicationActionableCount reads the count from a line that says nothing
// else. CodeRabbit changes the markup around it (bold; since 31 Dec 2026 a
// heading whose number is a link), so the text is compared as it renders.
// Unformatted text is prose, not CodeRabbit's heading.
func publicationActionableCount(line string) (int, bool) {
	line = strings.TrimRight(line, " \t")
	text := publicationHeadingMark.ReplaceAllString(line, "")
	text = submittedCountMarkdownLink.ReplaceAllString(text, "${1}")
	text = strings.NewReplacer("*", "", "_", "").Replace(submittedRenderedCountText(text))
	match := publicationActionable.FindStringSubmatch(strings.TrimSpace(text))
	if match == nil || text == line {
		return 0, false
	}
	count, _ := strconv.Atoi(match[1] + match[2])
	return count, true
}

var publicationHTMLBlockTag = regexp.MustCompile(`(?i)</?(pre|blockquote)(?:[ \t/>]|$)`)
var publicationCommand = regexp.MustCompile(`(?i)@coderabbitai[ \t]+(?:full[ \t]+review|review|resume)(?:[ \t]|$)`)

type publicationBatch struct {
	publication, attempt string
	ordinal, total       int
}

// publicationVisibleLines conservatively excludes fenced/indented code,
// Markdown quotes and HTML pre/blockquote content. It does not rewrite bodies
// or interpret arbitrary HTML as trusted marker syntax.
func publicationVisibleLines(body string) []string {
	return publicationLines(body, false)
}

// Commands can share a line with an ordinary comment. Marker recognition
// always uses the original lines so hidden text cannot create proof.
func publicationLines(body string, commands bool) []string {
	var lines []string
	var fence byte
	fenceLength := 0
	pre, quote := 0, 0
	hiddenComment := false
	opensFence := func(trimmed string) bool {
		if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
			return false
		}
		n := 3
		for n < len(trimmed) && trimmed[n] == trimmed[0] {
			n++
		}
		if !fenceInfo(trimmed[0], trimmed[n:]) {
			return false
		}
		fence, fenceLength = trimmed[0], n
		return true
	}
	updateDepth := func(text string) bool {
		tags := publicationHTMLBlockTag.FindAllStringSubmatch(text, -1)
		for _, tag := range tags {
			depth := &pre
			if strings.EqualFold(tag[1], "blockquote") {
				depth = &quote
			}
			if strings.HasPrefix(tag[0], "</") {
				if *depth > 0 {
					*depth--
				}
			} else {
				*depth++
			}
		}
		return len(tags) > 0
	}
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if fence != 0 {
			if indent <= 3 {
				n := 0
				for n < len(trimmed) && trimmed[n] == fence {
					n++
				}
				if n >= fenceLength && strings.Trim(trimmed[n:], " \t") == "" {
					fence = 0
				}
			}
			continue
		}
		// Inside an ordinary HTML comment these are comment bytes, not
		// Markdown quoting/code. Its terminator must still end that scope.
		if !hiddenComment && strings.HasPrefix(trimmed, ">") {
			continue
		}
		if !hiddenComment && (indent > 3 || strings.HasPrefix(trimmed, "\t")) {
			continue
		}
		if commands {
			// Markdown fences own the whole line, including any apparent
			// comment in the info string.
			if !hiddenComment && pre == 0 && quote == 0 && opensFence(trimmed) {
				continue
			}
			line = maskInlineCode(line, &hiddenComment)
			blocked := pre > 0 || quote > 0
			if !updateDepth(line) && !blocked && !strings.HasPrefix(strings.TrimSpace(line), ">") {
				lines = append(lines, line)
			}
			continue
		}
		if !hiddenComment && publicationMarker.MatchString(line) {
			if pre == 0 && quote == 0 {
				lines = append(lines, line)
			}
			continue
		}
		htmlBlock, sawComment, badMarker := pre > 0 || quote > 0, hiddenComment, false
		for rest := line; rest != ""; {
			if hiddenComment {
				end := strings.Index(rest, "-->")
				if end < 0 {
					break
				}
				hiddenComment = false
				rest = rest[end+3:]
				continue
			}
			start := strings.Index(rest, "<!--")
			outside := rest
			if start >= 0 {
				outside = rest[:start]
			}
			if (sawComment || start >= 0) && pre == 0 && quote == 0 && !publicationHTMLBlockTag.MatchString(outside) && strings.Contains(strings.ToLower(outside), "coderabbit-review-publication") {
				badMarker = true
			}
			// Tags before/after comments still update quote depth. Tags inside
			// comments, including multiline comments, never do.
			if updateDepth(outside) {
				htmlBlock = true
			}
			if start < 0 {
				break
			}
			rest = rest[start+4:]
			comment := rest
			if end := strings.Index(comment, "-->"); end >= 0 {
				comment = comment[:end]
			}
			// A visible malformed protocol comment is conflicting evidence;
			// ordinary comments cannot expose their nested content as markers.
			badMarker = badMarker || pre == 0 && quote == 0 && strings.Contains(strings.ToLower(comment), "coderabbit-review-publication")
			hiddenComment, sawComment = true, true
		}
		if badMarker {
			lines = append(lines, line)
			continue
		}
		if htmlBlock || sawComment {
			continue
		}
		if opensFence(trimmed) {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// Since 12 Dec 2026 (FireController #168, CodeRabbit's per-review plan) a
// single-batch review body can carry a second marker of the same provider
// attempt with a different publication ID. Both name this one review, so the
// first publication ID is kept. Any other repeat (an identical copy, another
// attempt, or a multi-batch marker) stays conflicting.
func publicationBatchMarker(body string) (publicationBatch, bool, bool) {
	var batch publicationBatch
	found, extra := false, false
	for _, line := range publicationVisibleLines(body) {
		if !strings.Contains(strings.ToLower(line), "coderabbit-review-publication") {
			continue
		}
		match := publicationMarker.FindStringSubmatch(line)
		if match == nil {
			return batch, false, true
		}
		ordinal, _ := strconv.Atoi(match[3])
		total, _ := strconv.Atoi(match[4])
		if ordinal > total || total > 200 {
			return batch, false, true
		}
		next := publicationBatch{match[1], match[2], ordinal, total}
		if found {
			// The per-review plan adds its own single-batch marker of the same
			// attempt beside the publication's marker, which may span batches.
			// Keep the marker that carries the batching; more is a conflict.
			if extra || next.publication == batch.publication || next.attempt != batch.attempt || (batch.total != 1 && next.total != 1) {
				return batch, false, true
			}
			if next.total != 1 {
				batch = next
			}
			extra = true
			continue
		}
		batch = next
		found = true
	}
	return batch, found, false
}

func publicationRootCount(body string) (int, bool) {
	count, matches := 0, 0
	for _, line := range publicationVisibleLines(body) {
		if !strings.Contains(line, "Actionable comments posted") {
			continue
		}
		read, ok := publicationActionableCount(line)
		if !ok {
			return 0, false
		}
		count = read
		matches++
	}
	return count, matches == 1 && count <= 200
}

func publicationActor(a, b Author) bool { return a.ID == b.ID && a.Kind == b.Kind }

// Foreign Bot reports are not inferred request authorities merely because
// they were edited. This is a current-source policy, not proof of their old
// bodies: any provider mention, even quoted/hidden, retains the edit barrier.
// Source-owned actor kind is required; a bot-looking login or body is not enough.
func publicationUnrelatedBotReport(comment IssueComment, postingAuthor Author) bool {
	return comment.Author.Kind == "Bot" && comment.Author.ID != postingAuthor.ID &&
		!strings.Contains(strings.ToLower(comment.Body), "coderabbit")
}

func publicationValidActor(a Author) bool {
	_, err := normalizeActor(githubActor{ID: a.ID, Login: a.Login, Type: a.Kind})
	return err == nil
}

func validPublicationSnapshot(s HostedPublicationSnapshot) bool {
	return validHostedSnapshot(s, nil)
}

func validHostedArchiveSnapshot(s HostedPublicationSnapshot, provider Author) bool {
	return publicationValidActor(provider) && provider.Kind == "Bot" && validHostedSnapshot(s, &provider)
}

func publicationIssueClockValid(c IssueComment, observedAt time.Time) bool {
	return !c.UpdatedAt.Before(c.CreatedAt) && !c.UpdatedAt.After(observedAt)
}

func publicationHasReviewCommand(body string) bool {
	for _, line := range publicationLines(body, true) {
		if publicationCommand.MatchString(line) {
			return true
		}
	}
	return false
}

// Native attribution validates every clock. Passive archive collection can
// retain unrelated chatter with contradictory clocks, but never uses it to
// establish a command window or native trigger ownership.
func validHostedSnapshot(s HostedPublicationSnapshot, archiveProvider *Author) bool {
	if len(s.IssueComments) > githubMaxItems || len(s.Reviews) > githubMaxItems || len(s.ReviewComments) > githubMaxItems || len(s.IssueComments)+len(s.Reviews)+len(s.ReviewComments) > githubMaxItems {
		return false
	}
	total := 0
	add := func(body string) bool { total += len(body); return total <= githubMaxAggregate && validBody(body) }
	seen := map[int64]bool{}
	for _, c := range s.IssueComments {
		if c.ID <= 0 || seen[c.ID] || !add(c.Body) || !publicationValidActor(c.Author) || !hostedTriggerTime(c.CreatedAt) || !hostedTriggerTime(c.UpdatedAt) {
			return false
		}
		if !publicationIssueClockValid(c, s.ObservedAt) && (archiveProvider == nil || publicationActor(c.Author, *archiveProvider) || publicationHasReviewCommand(c.Body)) {
			return false
		}
		seen[c.ID] = true
	}
	seen = map[int64]bool{}
	for _, r := range s.Reviews {
		if r.ID <= 0 || seen[r.ID] || !add(r.Body) || !publicationValidActor(r.Author) || !validSHA(r.HeadSHA) {
			return false
		}
		seen[r.ID] = true
		switch r.State {
		case "pending":
			if !r.SubmittedAt.IsZero() {
				return false
			}
		case "commented", "approved", "changes_requested", "dismissed":
			if !hostedTriggerTime(r.SubmittedAt) || r.SubmittedAt.After(s.ObservedAt) {
				return false
			}
		default:
			return false
		}
	}
	seen = map[int64]bool{}
	for _, c := range s.ReviewComments {
		if c.ID <= 0 || seen[c.ID] || c.ReviewID <= 0 || c.InReplyToID < 0 || c.InReplyToID == c.ID || !add(c.Body) || !publicationValidActor(c.Author) || !validRepoPath(c.Path) || !validSHA(c.HeadSHA) || !validSHA(c.OriginalHeadSHA) || !validReviewCommentLocation(c) || !hostedTriggerTime(c.CreatedAt) || !hostedTriggerTime(c.UpdatedAt) || c.UpdatedAt.Before(c.CreatedAt) || c.UpdatedAt.After(s.ObservedAt) {
			return false
		}
		seen[c.ID] = true
	}
	return true
}

// A strict finished-command reply is diagnostic only. It cannot supply an
// inventory, comparison, run identity or completion time. The caller has already
// validated the complete snapshot and original trigger; reuse that resolver's
// closing boundary rather than independently guessing the command window.
func publicationFinishedInventoryUnproven(snapshot HostedPublicationSnapshot, result HostedPublication, provider Author, closing time.Time) bool {
	inside := func(at time.Time) bool {
		return at.After(result.Trigger.CreatedAt) && (closing.IsZero() || at.Before(closing))
	}
	for _, review := range snapshot.Reviews {
		if publicationActor(review.Author, provider) && review.State == "pending" {
			return false
		}
	}
	count := 0
	for _, comment := range snapshot.IssueComments {
		if !publicationActor(comment.Author, provider) || !inside(comment.UpdatedAt) {
			continue
		}
		if standingFinishedAck(comment.Body) {
			if !inside(comment.CreatedAt) {
				return false
			}
			count++
		} else if inside(comment.CreatedAt) {
			// A different fresh provider reply may be an unknown command outcome.
			// Older mutable standing comments are allowed to remain unsupported.
			return false
		}
	}
	return count == 1
}

// ResolveHostedPublication performs no I/O and does not initiate or retry any
// provider action. Incomplete/ambiguous evidence never proves absence of a post.
func ResolveHostedPublication(snapshot HostedPublicationSnapshot, intent HostedTriggerIntent, postingAuthor, providerAuthor Author, earliestPosting time.Time) (HostedPublication, error) {
	return resolveHostedPublication(snapshot, intent, postingAuthor, providerAuthor, earliestPosting, false)
}

// resolveHostedPublication with lenient set keeps every attribution check but
// turns a disagreeing or unreadable inline count into a Warning when roots are
// bound to the review. Without roots it stays strict: that is a clean claim.
func resolveHostedPublication(snapshot HostedPublicationSnapshot, intent HostedTriggerIntent, postingAuthor, providerAuthor Author, earliestPosting time.Time, lenient bool) (HostedPublication, error) {
	result := HostedPublication{State: "uncertain", Reason: "publication_not_proven", Batches: []HostedReview{}, Roots: []ReviewComment{}, EligibleReviews: []HostedReview{}, lenient: lenient}
	if !publicationValidActor(providerAuthor) || publicationActor(providerAuthor, postingAuthor) {
		return result, invalidSelector()
	}
	trigger, err := RecoverHostedTrigger(snapshot.IssueComments, snapshot.Complete, intent, postingAuthor, earliestPosting, snapshot.ObservedAt)
	if err != nil {
		return result, err
	}
	result.Trigger = trigger
	if !validPublicationSnapshot(snapshot) {
		result.State, result.Reason = "ambiguous", "invalid_publication_evidence"
		return result, nil
	}
	if trigger.State != "adopted" {
		result.State, result.Reason = trigger.State, trigger.Reason
		return result, nil
	}
	result.State = "active"
	// A later command closes this trigger's attribution window. Relevant edited
	// comments may have removed a command; unrelated foreign Bot reports do not
	// become inferred request authorities solely through an edit.
	closing := publicationClosingTime(snapshot, trigger, postingAuthor, providerAuthor)
	for _, review := range snapshot.Reviews {
		if !publicationActor(review.Author, providerAuthor) || review.HeadSHA != intent.HeadSHA || review.SubmittedAt.IsZero() || !review.SubmittedAt.After(trigger.CreatedAt) || review.State != "commented" && review.State != "approved" && review.State != "changes_requested" {
			continue
		}
		if !closing.IsZero() && !review.SubmittedAt.Before(closing) {
			continue
		}
		result.EligibleReviews = append(result.EligibleReviews, review)
	}
	sort.Slice(result.EligibleReviews, func(i, j int) bool { return result.EligibleReviews[i].ID < result.EligibleReviews[j].ID })
	if publicationRateLimited(snapshot, result, providerAuthor, closing) || publicationChatLimited(snapshot, result, providerAuthor, postingAuthor, closing) {
		result.State, result.Reason = "rate_limited", "hosted_review_rate_limited"
		return result, nil
	}
	if refusedAt := publicationCommandRejected(snapshot, result, providerAuthor, closing, "Head commit changed."); !refusedAt.IsZero() {
		result.State, result.Reason, result.FinishedAt = "failed", "hosted_review_skipped", refusedAt
		return result, nil
	}
	if publicationSkipped(snapshot, result, providerAuthor, closing) {
		result.State, result.Reason = "failed", "hosted_review_skipped"
		return result, nil
	}
	result.CommandFinished = publicationFinishedInventoryUnproven(snapshot, result, providerAuthor, closing)
	batches := map[int]HostedReview{}
	total := 0
	for _, review := range result.EligibleReviews {
		marker, found, bad := publicationBatchMarker(review.Body)
		if bad {
			result.State, result.Reason = "ambiguous", "conflicting_publication_evidence"
			return result, nil
		}
		if !found {
			continue
		}
		if total != 0 && (marker.publication != result.PublicationID || marker.attempt != result.ProviderAttemptID || marker.total != total) {
			result.State, result.Reason = "ambiguous", "conflicting_publication_evidence"
			return result, nil
		}
		if _, duplicate := batches[marker.ordinal]; duplicate {
			result.State, result.Reason = "ambiguous", "conflicting_publication_evidence"
			return result, nil
		}
		result.PublicationID, result.ProviderAttemptID, total = marker.publication, marker.attempt, marker.total
		batches[marker.ordinal] = review
	}
	if total == 0 {
		if submitted, proven := resolveSubmittedReview(snapshot, result, intent, providerAuthor, closing); proven {
			return submitted, nil
		}
		result = resolveStandingZero(snapshot, result, intent, providerAuthor, closing)
		if result.State == "attributed" || result.State == "ambiguous" {
			return result, nil
		}
		if result.CommandFinished {
			result.State, result.Reason = "uncertain", "hosted_finished_inventory_unproven"
			return result, nil
		}
		if !closing.IsZero() {
			result.State, result.Reason = "uncertain", "attribution_window_closed"
		}
		return result, nil
	}
	for ordinal := 1; ordinal <= total; ordinal++ {
		if batch, ok := batches[ordinal]; ok {
			result.Batches = append(result.Batches, batch)
		}
	}
	reviewIDs := map[int64]bool{}
	for _, review := range result.Batches {
		reviewIDs[review.ID] = true
	}
	for _, comment := range snapshot.ReviewComments {
		if !reviewIDs[comment.ReviewID] || comment.InReplyToID != 0 {
			continue
		}
		copy := comment
		copy.Line = copyPublicationLine(comment.Line)
		copy.StartLine = copyPublicationLine(comment.StartLine)
		copy.OriginalLine = copyPublicationLine(comment.OriginalLine)
		copy.OriginalStartLine = copyPublicationLine(comment.OriginalStartLine)
		result.Roots = append(result.Roots, copy)
	}
	sort.Slice(result.Roots, func(i, j int) bool { return result.Roots[i].ID < result.Roots[j].ID })
	if len(batches) != total {
		result.Reason = "missing_publication_batches"
		return result, nil
	}
	count, ok := publicationRootCount(batches[1].Body)
	if !ok && total == 1 && bodyOnlyReview(batches[1].Body) {
		// Only body findings (architecture rows, outside the diff): no
		// inline count line, and no inline comment may be attached
		// (FireController #166, #162).
		count, ok = 0, true
	}
	if !ok {
		count, ok = publicationSplitActionableCount(snapshot, result, batches[1].Body, providerAuthor, intent.HeadSHA, closing)
	}
	if !ok {
		// Omitted counts require one complete batch. Unknown collections and
		// fresh orphan roots cannot prove positive or empty inventory.
		completeInventory := total == 1 && snapshot.ReviewComments != nil
		for _, comment := range snapshot.ReviewComments {
			if comment.InReplyToID == 0 && !reviewIDs[comment.ReviewID] && publicationActor(comment.Author, providerAuthor) &&
				publicationActivityInWindow(comment.CreatedAt, comment.UpdatedAt, trigger.CreatedAt, closing) {
				completeInventory = false
			}
		}
		if completeInventory && !publicationSummaryOnly(result) && !publicationInlineInventory(result) {
			result.FinishedAt = markedReviewCompletion(snapshot, &result, providerAuthor, closing)
			result.markedWithoutRoots = !result.FinishedAt.IsZero()
			completeInventory = result.markedWithoutRoots
		}
		if !completeInventory {
			checkOnly := completePreMergeCheckOnly(snapshot, result, providerAuthor, closing)
			if result.finishedWithoutInventory || checkOnly && !preMergeReviewedFiles(result.Batches[0].Body) {
				result.finishedWithoutInventory = true
				result.State, result.Reason = "uncertain", "hosted_finished_inventory_unproven"
				return result, nil
			}
			// A check-only review that names the files it reviewed proves
			// code coverage: it is complete, its failed checks the findings.
			result.preMergeReviewed = checkOnly
			if !checkOnly {
				if total == 1 && len(result.EligibleReviews) == 1 && publicationCountAbsent(result) &&
					snapshot.ReviewComments != nil && hostedReportedProcessingFailure(batches[1].Body) &&
					result.CommandFinished {
					result.State, result.Reason = "uncertain", "hosted_finished_inventory_unproven"
					return result, nil
				}
				// Without inline comments only the review's own list can show
				// that everything was read (decodeHostedFindings).
				result.unconfirmed = len(result.Roots) == 0
				if listed, _ := hostedListedFindings(result); !lenient || result.unconfirmed && (snapshot.ReviewComments == nil || listed == 0 || !publicationCountAbsent(result)) {
					result.State, result.Reason = "ambiguous", "invalid_actionable_count"
					return result, nil
				}
				result.Warnings = append(result.Warnings, fmt.Sprintf("FireController could not confirm CodeRabbit's inline finding count; it imported the %d inline comments attached to the review. "+HostedFindingsMissing, len(result.Roots)))
			}
		}
		count = len(result.Roots)
	}
	for _, review := range result.Batches {
		if review.SubmittedAt.After(result.FinishedAt) {
			result.FinishedAt = review.SubmittedAt
		}
	}
	for _, comment := range result.Roots {
		if !publicationActor(comment.Author, providerAuthor) || comment.OriginalHeadSHA != intent.HeadSHA || comment.CreatedAt.Before(trigger.CreatedAt) {
			result.State, result.Reason = "ambiguous", "root_binding_mismatch"
			return result, nil
		}
	}
	if !hostedInlineCountMatches(result.Roots, count) {
		if !lenient || len(result.Roots) == 0 {
			result.State, result.Reason = "ambiguous", "root_count_mismatch"
			return result, nil
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("CodeRabbit's summary counted %d inline findings but %d inline comments are attached to the review; FireController imported the attached comments. "+HostedFindingsMissing, count, len(result.Roots)))
	}
	result.State, result.Reason = "attributed", "publication_inventory_attributed"
	return result, nil
}

func copyPublicationLine(line *int64) *int64 {
	if line == nil {
		return nil
	}
	value := *line
	return &value
}

// Shared attribution window for published inventory and its separate comparison metadata.
func publicationClosingTime(snapshot HostedPublicationSnapshot, trigger HostedTriggerRecovery, postingAuthor, providerAuthor Author) time.Time {
	var closing time.Time
	for _, comment := range snapshot.IssueComments {
		if comment.ID == trigger.CommentID || publicationActor(comment.Author, providerAuthor) {
			continue
		}
		if !comment.UpdatedAt.Equal(comment.CreatedAt) && !comment.UpdatedAt.Before(trigger.CreatedAt) && !publicationUnrelatedBotReport(comment, postingAuthor) {
			// The original command may have acted before this edit. Its
			// earliest possible effect is the later of creation and our trigger.
			when := comment.CreatedAt
			if when.Before(trigger.CreatedAt) {
				when = trigger.CreatedAt
			}
			if closing.IsZero() || when.Before(closing) {
				closing = when
			}
			continue
		}
		if !publicationHasReviewCommand(comment.Body) {
			continue
		}
		when := comment.CreatedAt
		if when.Before(trigger.CreatedAt) {
			if comment.UpdatedAt.Before(trigger.CreatedAt) {
				continue
			}
			when = trigger.CreatedAt
		}
		if closing.IsZero() || when.Before(closing) {
			closing = when
		}
	}
	return closing
}

// The change-stack link names the finding, independently of the row's
// actionable-inline annotation. Never follow the link or use it as scope proof.
var publicationInlineLink = regexp.MustCompile(`^<li><a href="https://app\.coderabbit\.ai/change-stack/[^"#<>]+/commits/([a-f0-9]{40})/runs/[^"#<>]+#finding-([a-f0-9]{24})">.+</a><!-- actionable-inline:[a-f0-9]{64} --></li>$`)

var publicationFindingLink = regexp.MustCompile(`href="[^"<>]*#finding-`)

// A root's current version can carry activity independently of its creation.
// Use the same half-open attribution window for each inventory proof.
func publicationActivityInWindow(created, updated, opened, closing time.Time) bool {
	inside := func(at time.Time) bool {
		return !at.Before(opened) && (closing.IsZero() || at.Before(closing))
	}
	return inside(created) || inside(updated)
}

// publicationSplitActionableCount proves the root count of a publication in
// CodeRabbit's actionable-findings layout, which has no count heading, also
// when it is split over several batches. The first batch lists every
// actionable inline comment of the whole publication; that list must match the
// roots of all batches exactly, with no provider root activity on this head
// outside the batches within the trigger's attribution window.
func publicationSplitActionableCount(snapshot HostedPublicationSnapshot, result HostedPublication, summary string, provider Author, head string, closing time.Time) (int, bool) {
	if snapshot.ReviewComments == nil || len(result.Roots) == 0 {
		return 0, false
	}
	lines, sound := findingLines(summary)
	if !sound {
		return 0, false
	}
	layout, listed, linkCount := false, 0, 0
	linked := make(map[string]bool)
	for _, line := range lines {
		if line.code || line.quote != 0 || line.inComment {
			continue
		}
		if line.text == hostedActionableLayoutMarker {
			layout = true
		}
		// An extra malformed or joined row must not disappear from the list.
		linkCount += len(publicationFindingLink.FindAllString(line.text, -1))
		if fallbackActionableInline.MatchString(line.text) {
			listed++
		} else if link := publicationInlineLink.FindStringSubmatch(line.text); link != nil {
			if link[1] != head || linked[link[2]] {
				return 0, false
			}
			linked[link[2]] = true
			listed++
		}
	}
	// One inline root may carry several listed findings (FireController #134,
	// 6 Dec 2026: two schema.go findings in one root), so compare the list
	// with the findings the roots decode to, not the number of roots.
	if !layout || !publicationCountAbsent(result) {
		return 0, false
	}
	if len(linked) > 0 {
		// Every listed ID must match a distinct decoded finding across all
		// batches. A missing item and an unrelated extra can have equal counts.
		if len(linked) != listed || linkCount != listed {
			return 0, false
		}
		inventory := decodedHostedRoots(result.Roots)
		if !inventory.Complete || len(inventory.Findings) != listed {
			return 0, false
		}
		for _, finding := range inventory.Findings {
			if !linked[finding.Fingerprint] {
				return 0, false
			}
			delete(linked, finding.Fingerprint)
		}
	} else if linkCount != 0 || !hostedInlineCountMatches(result.Roots, listed) {
		return 0, false
	}
	batchIDs := map[int64]bool{}
	for _, review := range result.Batches {
		batchIDs[review.ID] = true
	}
	for _, root := range snapshot.ReviewComments {
		if !publicationActivityInWindow(root.CreatedAt, root.UpdatedAt, result.Trigger.CreatedAt, closing) {
			continue
		}
		if root.InReplyToID == 0 && publicationActor(root.Author, provider) && root.OriginalHeadSHA == head && !batchIDs[root.ReviewID] {
			return 0, false
		}
	}
	return listed, true
}
