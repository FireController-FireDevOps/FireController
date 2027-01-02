package reviewprovider

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var hostedFailedPreMergeHeader = regexp.MustCompile("^[*][*]Failed pre-merge checks \\([1-9][0-9]{0,2}\\)[*][*]$")

// A final, billed publication containing only pre-merge checks can prove the
// provider finished without proving code coverage. Keep this stricter than
// inventory parsing: no competing publication, reply, or attached code root.
func completePreMergeCheckOnly(snapshot HostedPublicationSnapshot, result HostedPublication, provider Author, closing time.Time) bool {
	if len(result.Batches) != 1 || len(result.EligibleReviews) != 1 || len(result.Roots) != 0 ||
		snapshot.ReviewComments == nil || !publicationCountAbsent(result) || !closing.IsZero() {
		return false
	}
	review := result.Batches[0]
	if review.State != "commented" || !strings.HasPrefix(review.Body, "<!-- coderabbit-ai-generated:v1 -->") {
		return false
	}
	for _, other := range snapshot.Reviews {
		if other.ID != review.ID && publicationActor(other.Author, provider) &&
			(other.State == "pending" || !other.SubmittedAt.Before(result.Trigger.CreatedAt)) {
			return false
		}
	}
	for _, root := range snapshot.ReviewComments {
		if root.InReplyToID == 0 && publicationActor(root.Author, provider) &&
			(!root.CreatedAt.Before(result.Trigger.CreatedAt) || !root.UpdatedAt.Before(result.Trigger.CreatedAt)) {
			return false
		}
	}
	for _, reply := range snapshot.IssueComments {
		if publicationActor(reply.Author, provider) && !reply.CreatedAt.Before(result.Trigger.CreatedAt) && !standingFinishedAck(reply.Body) {
			return false
		}
	}
	lines, sound := findingLines(review.Body)
	if !sound {
		return false
	}
	for _, l := range lines {
		if !l.code && l.quote == 0 && hasFindingMarker(l.text) {
			return false // A marked finding is not a check-only result.
		}
		// An explicit legacy outside-diff group prevents check-only
		// completion even when its provider items use Markdown quoting.
		if !l.code && !l.inComment && findingOutsideHeader.MatchString(l.text) {
			return false
		}
	}
	header, run, charged := 0, 0, 0
	rich := false
	for _, line := range publicationVisibleLines(review.Body) {
		switch {
		case hostedFailedPreMergeHeader.MatchString(line):
			header++
		case strings.HasPrefix(line, "<summary><strong>Pre-merge checks:"):
			header++
			rich = true
		case standingRunID.MatchString(line):
			run++
		case standingAvailability.MatchString(line):
			charged++
		case strings.Contains(strings.ToLower(line), "architecture findings"):
			return false
		case strings.Contains(strings.ToLower(line), "outside diff") ||
			strings.Contains(strings.ToLower(line), "outside-diff") ||
			strings.Contains(strings.ToLower(line), "additional comment") ||
			strings.Contains(strings.ToLower(line), "minor comment") ||
			strings.Contains(strings.ToLower(line), "duplicate comment") ||
			strings.Contains(strings.ToLower(line), "nitpick"):
			return false
		}
	}
	if header != 1 || run != 1 || charged != 1 {
		return false
	}
	if !rich {
		return true
	}
	_, count, selected, scoped := parseSubmittedReviewLoose(review.Body, review.HeadSHA)
	return scoped && count == -1 && len(selected) != 0 && len(richPreMergeCheckNames(review.Body)) != 0
}

// HostedCheckOnlyFinished validates the immutable admitted comparison before a
// check-only or Review info publication enters incomplete recovery. It cannot
// establish a completed or clean code review.
func HostedCheckOnlyFinished(publication HostedPublication, headSHA, parentSHA, mergeBaseSHA string) bool {
	if !publication.finishedWithoutInventory || publication.State != "uncertain" ||
		publication.Reason != "hosted_finished_inventory_unproven" {
		return false
	}
	publication.State = "attributed"
	_, ok := ResolveHostedComparison(publication, headSHA, parentSHA, mergeBaseSHA)
	return ok
}

// CodeRabbit lists the files it reviewed in a "Files selected for processing:
// N" summary. A complete list on a check-only review is the proof of code
// coverage that a bare check report lacks.
func preMergeReviewedFiles(body string) bool {
	lines, sound := findingLines(body)
	if !sound {
		return false
	}
	lines = metadataQuotedLines(lines)
	var selected map[string]bool
	ignored := map[string]bool{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.hidden || line.quote != 0 {
			continue
		}
		if line.text == "<details>" {
			if end, valid := findingBlock(lines, i, 0); valid && looseExample(lines, i, end) {
				i = end
				continue
			}
		}
		if match := standingIgnoredFile.FindStringSubmatch(line.text); match != nil {
			ignored[match[1]] = true
		}
		if match := looseSelectedHeader.FindStringSubmatch(strings.TrimSpace(looseTag.ReplaceAllString(line.text, ""))); match != nil {
			if selected != nil {
				return false
			}
			selected = looseSelectedFiles(lines, i)
			if len(selected) == 0 || match[1] != strconv.Itoa(len(selected)) {
				return false
			}
		}
	}
	for path := range ignored {
		if selected[path] {
			return false
		}
	}
	return len(selected) > 0
}

var hostedPreMergeItem = regexp.MustCompile("^- `?([A-Za-z0-9][A-Za-z0-9 ._/()-]{0,119}?)`?$")

// preMergeChecks reads a check-only review that reviewed files: it found no
// code findings. Its failed pre-merge checks are about the PR (such as its
// description), not code, and have no file or line, so like the pre-merge
// checks of any other review they are not findings; each is shown on the
// review as a note with CodeRabbit's fix text.
func (d *findingDecoder) preMergeChecks(review HostedReview) {
	if checks := richPreMergeCheckNames(review.Body); len(checks) != 0 {
		for _, check := range checks {
			d.addCoverageLimit("CodeRabbit reported a pre-merge check warning: " + check + ".")
		}
		return
	}
	lines, ok := findingLines(review.Body)
	if !ok {
		d.fail("finding_format_unsupported")
		return
	}
	inList, found, declared := false, 0, 0
	for _, line := range lines {
		if line.hidden || line.code || line.quote != 0 {
			continue
		}
		text := strings.TrimSpace(line.text)
		if hostedFailedPreMergeHeader.MatchString(text) {
			if inList {
				d.fail("finding_format_unsupported")
				return
			}
			count := strings.TrimSuffix(strings.TrimPrefix(text, "**Failed pre-merge checks ("), ")**")
			declared, _ = strconv.Atoi(count)
			inList = true
			continue
		}
		if !inList || text == "" {
			continue
		}
		match := hostedPreMergeItem.FindStringSubmatch(text)
		if match == nil {
			break
		}
		found++
		note := "CodeRabbit's pre-merge check failed: " + match[1] + "."
		if i := strings.Index(review.Body, "\n- "+match[1]+":\n"); i >= 0 {
			detail := review.Body[i+len(match[1])+5:]
			if j := strings.Index(detail, "\n\n"); j >= 0 {
				detail = detail[:j]
			}
			note += " " + strings.Join(strings.Fields(detail), " ")
		}
		if len(note) > 1000 {
			note = strings.ToValidUTF8(note[:997], "") + "..."
		}
		d.addCoverageLimit(note)
	}
	if found == 0 || found != declared {
		d.fail("finding_format_unsupported")
	}
}
