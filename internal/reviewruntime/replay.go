package reviewruntime

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// Capture replay reads every retained provider capture again with this build
// and reports what it proves, so a deploy can compare two builds on real
// traffic before the new one goes live (docs/review-replay.md). It performs no
// provider work and writes nothing to the journal.

const (
	replayAllowance = "allowance"
	replayHosted    = "hosted"
	replayCLI       = "cli"
)

// ReplayFinding identifies a finding without its text: a result file must not
// become a second copy of private review content.
type ReplayFinding struct {
	Key string `json:"key"`
	// At is the file position, which pairs a finding whose text-derived
	// provider key changed between builds.
	At       string `json:"at"`
	Mark     string `json:"mark,omitempty"`
	Severity string `json:"severity,omitempty"`
	Text     string `json:"text"`
}

// ReplayOutcome is what this build reads from one retained capture.
type ReplayOutcome struct {
	Capture string `json:"capture"`
	Attempt string `json:"attempt"`
	Channel string `json:"channel"`
	// Proven is a settled answer: a complete review, or a stated allowance.
	Proven bool   `json:"proven,omitempty"`
	State  string `json:"state"`
	// Until is the stated end of a cooldown.
	Until      string          `json:"until,omitempty"`
	Processing bool            `json:"processing,omitempty"`
	Findings   []ReplayFinding `json:"findings,omitempty"`
	Limits     int             `json:"limits,omitempty"`
	// Imported marks the capture the live service took this review from.
	Imported bool `json:"imported,omitempty"`
	// Short marks a review read as complete with fewer findings than the one
	// the live service later imported for the same attempt.
	Short bool `json:"short,omitempty"`
	// Differs marks an imported capture this build no longer reads the same way.
	Differs bool `json:"differs,omitempty"`
}

// Key identifies the capture across builds.
func (o ReplayOutcome) Key() string { return o.Attempt + o.Capture }

// ReplayReport holds the outcomes and what could not be replayed.
type ReplayReport struct {
	Outcomes []ReplayOutcome
	// Missing captures were removed by retention, or are unreadable on disk.
	Missing int
	// Skipped captures did not fit the time budget. SkippedPolls counts those
	// that only show a review on its way to a later capture.
	Skipped, SkippedPolls int
	// EndingsRead is when the last capture that isn't a poll was read.
	EndingsRead time.Time
	// Unavailable captures hit a local storage limit, not their own content.
	Unavailable int
	// Unreached holds the ReplayOutcome.Key of every skipped or unavailable capture.
	Unreached map[string]bool
}

type replayItem struct {
	project, attempt, channel string
	ref                       CaptureReference
	imported                  string
	recorded                  []ReplayFinding
	// poll is a review capture that was neither imported nor the last one.
	poll bool
}

func (i replayItem) key() string {
	return ReplayOutcome{Attempt: i.attempt, Capture: i.ref.SHA256}.Key()
}

// ReplayRetained replays captures observed at or after since until ctx ends:
// how each review and allowance question ended, then the polls in between,
// newest first within each. An allowance query is polled many times, so only its last
// capture, which holds any reply, is read. The store must be a private copy or a snapshot.
func ReplayRetained(ctx context.Context, db *sql.DB, engine *reviewexec.Engine, hosted *HostedCaptureStore, cli *CaptureStore, since time.Time, workers int) (ReplayReport, error) {
	report := ReplayReport{Unreached: map[string]bool{}}
	items, err := replayItems(ctx, db, since, hosted != nil, cli != nil)
	if err != nil {
		return report, err
	}
	skip := func(item replayItem) {
		report.Skipped++
		if item.poll {
			report.SkippedPolls++
		}
		report.Unreached[item.key()] = true
	}
	queue := make(chan replayItem)
	var mu sync.Mutex
	var group sync.WaitGroup
	for range max(workers, 1) {
		group.Go(func() {
			for item := range queue {
				outcome, err := replayOne(ctx, engine, hosted, cli, item)
				mu.Lock()
				if !item.poll {
					report.EndingsRead = time.Now()
				}
				switch {
				case err == nil:
					report.Outcomes = append(report.Outcomes, outcome)
				case ctx.Err() != nil:
					skip(item)
				case replayMissing(err):
					report.Missing++
				default:
					report.Unavailable++
					report.Unreached[item.key()] = true
				}
				mu.Unlock()
			}
		})
	}
	sent := 0
feed:
	for _, item := range items {
		select {
		case queue <- item:
			sent++
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	group.Wait()
	for _, item := range items[sent:] {
		skip(item)
	}
	slices.SortFunc(report.Outcomes, func(a, b ReplayOutcome) int {
		return strings.Compare(a.Key(), b.Key())
	})
	return report, nil
}

// replayRefusal names a deterministic refusal, which is an outcome of this
// build; a storage limit or an ended context is not.
func replayRefusal(err error) (string, bool) {
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Status == 503 || failure.Code == "overloaded" {
		return "", false
	}
	return "refused:" + failure.Code, true
}

func replayMissing(err error) bool {
	var failure *core.Error
	return errors.As(err, &failure) && failure.Code == "capture_unavailable"
}

func replayItems(ctx context.Context, db *sql.DB, since time.Time, hosted, cli bool) ([]replayItem, error) {
	type recorded struct {
		sha      string
		findings []ReplayFinding
		channel  string
		finished string
		project  string
	}
	evidence := map[string]recorded{}
	rows, err := db.QueryContext(ctx, `SELECT project_id,attempt_id,body_json FROM review_execution_evidence`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var project, attempt, body string
		if err := rows.Scan(&project, &attempt, &body); err != nil {
			rows.Close()
			return nil, err
		}
		var retained reviewexec.ReviewEvidence
		if json.Unmarshal([]byte(body), &retained) != nil {
			continue
		}
		channel := replayCLI
		if retained.Capture.Hosted != nil {
			channel = replayHosted
		}
		evidence[attempt] = recorded{sha: retained.Capture.CaptureSHA256, findings: replayFindings(retained.Capture), channel: channel, finished: retained.Capture.FinishedAt, project: project}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	type dated struct {
		replayItem
		at       time.Time
		position int64
	}
	var items []dated
	if hosted {
		// Stored UTC stamps omit trailing fractional zeros. A whole
		// second ends in Z, which sorts after every fraction of it.
		// Narrow by whole seconds, then compare instants below.
		floor := since.UTC().Format("2006-01-02T15:04:05")
		rows, err := db.QueryContext(ctx, `SELECT project_id,attempt_id,capture_sha256,capture_bytes,coalesce(json_extract(body_json,'$.input.kind'),''),json_extract(body_json,'$.input.observed_at'),position FROM review_hosted_observations o WHERE json_extract(body_json,'$.input.observed_at')>=?
			AND (coalesce(json_extract(body_json,'$.input.kind'),'')<>'allowance_query' OR position=(SELECT max(position) FROM review_hosted_observations l WHERE l.attempt_id=o.attempt_id AND json_extract(l.body_json,'$.input.kind')='allowance_query'))`, floor)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var item dated
			var kind, observed string
			if err := rows.Scan(&item.project, &item.attempt, &item.ref.SHA256, &item.ref.Bytes, &kind, &observed, &item.position); err != nil {
				rows.Close()
				return nil, err
			}
			item.at, err = time.Parse(time.RFC3339Nano, observed)
			if err != nil {
				rows.Close()
				return nil, errors.New("invalid hosted observation time")
			}
			if item.at.Before(since) || len(item.ref.SHA256) != 64 {
				continue
			}
			item.ref.ID = "review_capture_" + item.ref.SHA256[:32]
			item.channel = replayHosted
			if kind == "allowance_query" {
				item.channel = replayAllowance
			} else {
				item.imported, item.recorded = evidence[item.attempt].sha, evidence[item.attempt].findings
			}
			items = append(items, item)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	if cli {
		for attempt, e := range evidence {
			if e.channel != replayCLI {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, e.finished)
			if err != nil {
				return nil, errors.New("invalid CLI evidence time")
			}
			if !at.Before(since) {
				items = append(items, dated{replayItem: replayItem{project: e.project, attempt: attempt, channel: replayCLI, ref: CaptureReference{SHA256: e.sha}, imported: e.sha, recorded: e.findings}, at: at})
			}
		}
	}
	slices.SortFunc(items, func(a, b dated) int {
		return cmp.Or(b.at.Compare(a.at), strings.Compare(a.attempt, b.attempt), cmp.Compare(b.position, a.position), strings.Compare(b.ref.SHA256, a.ref.SHA256))
	})
	ended := map[string]bool{}
	var result, polls []replayItem
	for _, item := range items {
		if item.channel == replayHosted {
			item.poll = ended[item.attempt] && item.imported != item.ref.SHA256
			ended[item.attempt] = true
		}
		if item.poll {
			polls = append(polls, item.replayItem)
		} else {
			result = append(result, item.replayItem)
		}
	}
	return append(result, polls...), nil
}

func replayOne(ctx context.Context, engine *reviewexec.Engine, hosted *HostedCaptureStore, cli *CaptureStore, item replayItem) (outcome ReplayOutcome, failure error) {
	outcome = ReplayOutcome{Capture: item.ref.SHA256, Attempt: item.attempt, Channel: item.channel}
	// A capture that crashes the decoder is a result, not a replay failure.
	defer func() {
		if r := recover(); r != nil {
			outcome.Proven, outcome.State, outcome.Findings, failure = false, "decoder_panic", nil, nil
		}
	}()
	if item.channel == replayCLI {
		record, ref, err := cli.Read(ctx, item.attempt)
		if err != nil {
			return outcome, err
		}
		if ref.SHA256 != item.ref.SHA256 {
			return outcome, captureError("capture_unavailable")
		}
		review, err := reviewprovider.ParseCLIReviewArtifact(record.Capture.Stdout, record.Capture.ExitCode, "refs/firecontroller/review-base/"+item.attempt)
		if err != nil {
			outcome.State = "capture_invalid"
		} else {
			outcome.State, outcome.Proven, outcome.Limits = review.Outcome, review.Complete, len(review.CoverageLimits)
			outcome.Findings = replayFindings(reviewexec.ReviewEvidenceInput{Review: review})
		}
		replayRecorded(&outcome, item)
		return outcome, nil
	}
	record, err := hosted.Read(ctx, item.attempt, item.ref)
	if err != nil {
		return outcome, err
	}
	if item.channel == replayAllowance {
		observed, err := reviewprovider.ResolveHostedAllowance(reviewprovider.HostedAllowanceSnapshot{IssueComments: record.Snapshot.IssueComments, Complete: record.Snapshot.Complete, ObservedAt: record.Snapshot.ObservedAt}, record.Intent, record.PostingActor, record.ProviderActor, record.EarliestPosting)
		if err != nil {
			outcome.State = "allowance_invalid"
			return outcome, nil
		}
		outcome.State, outcome.Proven = observed.Reason, observed.State == "available_observed" || observed.State == "cooldown_observed"
		if !observed.RetryNotBefore.IsZero() {
			outcome.Until = observed.RetryNotBefore.UTC().Format(time.RFC3339)
		}
		for _, comment := range record.Snapshot.IssueComments {
			if comment.ID == observed.ResponseCommentID && observed.Reason == reviewprovider.HostedChatCooldownReason && reviewprovider.HostedChatLimitUnparsed(comment.Body, comment.CreatedAt) {
				outcome.State, outcome.Proven = "chat_limit_unparsed", false
			}
		}
		return outcome, nil
	}
	attempt, err := engine.ReplayAttempt(ctx, item.project, item.attempt)
	if err != nil {
		return outcome, err
	}
	// The importer saw this capture while the attempt was still active.
	attempt.State = "active"
	result, err := deriveHostedEvidenceInto(ctx, hosted, engine, attempt, record, CapturedHosted{Capture: item.ref, Reason: "capture_retained"}, hostedEvidenceSink{
		optionalArchitecture: true,
		evidence: func(input reviewexec.ReviewEvidenceInput) (reviewexec.Receipt, error) {
			if err := reviewexec.ValidateRetainedReviewCapture(input); err != nil {
				return reviewexec.Receipt{}, err
			}
			outcome.Findings, outcome.Limits = replayFindings(input), len(input.Review.CoverageLimits)
			return reviewexec.Receipt{}, nil
		},
		activity: func(reviewexec.ActivityEvidence) { outcome.Processing = true },
	})
	if err != nil {
		code, refused := replayRefusal(err)
		if !refused {
			return outcome, err
		}
		result = CapturedHosted{Reason: code}
	}
	outcome.Proven, outcome.State = result.Complete, result.Reason
	if result.rejectionState != "" {
		outcome.State = result.rejectionState + ":" + result.Reason
	}
	replayRecorded(&outcome, item)
	return outcome, nil
}

// replayRecorded compares one outcome with what the live service imported.
func replayRecorded(outcome *ReplayOutcome, item replayItem) {
	outcome.Imported = item.imported != "" && item.imported == outcome.Capture
	outcome.Short = outcome.Proven && !outcome.Imported && len(outcome.Findings) < len(item.recorded)
	outcome.Differs = outcome.Imported && replayLoses(item.recorded, outcome.Findings)
}

func replayLoses(before, after []ReplayFinding) bool {
	_, lost := replayPairs(before, after)
	return len(lost) > 0
}

func replayFindings(input reviewexec.ReviewEvidenceInput) []ReplayFinding {
	short := func(parts ...string) string {
		sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		return hex.EncodeToString(sum[:8])
	}
	result := make([]ReplayFinding, 0, len(input.Review.Findings))
	for i, finding := range input.Review.Findings {
		key := short(finding.Path, strconv.FormatInt(finding.StartLine, 10), strconv.FormatInt(finding.EndLine, 10), finding.Title)
		if input.Hosted != nil && i < len(input.Hosted.Sources) {
			key = short(input.Hosted.Sources[i].SourceKey)
		}
		mark := ""
		if input.Hosted != nil && i < len(input.Hosted.Sources) {
			mark = short(input.Hosted.Sources[i].Fingerprint)
		}
		result = append(result, ReplayFinding{Key: key, Mark: mark, At: short(finding.Path, strconv.FormatInt(finding.StartLine, 10)), Severity: finding.Severity, Text: short(finding.Path, finding.Title, finding.Detail)})
	}
	return result
}

// replayPairs matches findings by provider key, then by CodeRabbit's own
// fingerprint, then by file position. A finding once imported as raw text keeps
// its fingerprint when a later build reads it properly.
func replayPairs(before, after []ReplayFinding) (pairs [][2]ReplayFinding, lost []ReplayFinding) {
	used := make([]bool, len(after))
	take := func(match func(ReplayFinding) bool) (ReplayFinding, bool) {
		for i, finding := range after {
			if !used[i] && match(finding) {
				used[i] = true
				return finding, true
			}
		}
		return ReplayFinding{}, false
	}
	var unmatched []ReplayFinding
	for _, finding := range before {
		if next, ok := take(func(f ReplayFinding) bool { return f.Key == finding.Key }); ok {
			pairs = append(pairs, [2]ReplayFinding{finding, next})
		} else {
			unmatched = append(unmatched, finding)
		}
	}
	// Finish the strong matches for every finding before a shared
	// file position can take a later finding's fingerprint.
	var positions []ReplayFinding
	for _, finding := range unmatched {
		if next, ok := take(func(f ReplayFinding) bool { return finding.Mark != "" && f.Mark == finding.Mark }); ok {
			pairs = append(pairs, [2]ReplayFinding{finding, next})
		} else {
			positions = append(positions, finding)
		}
	}
	for _, finding := range positions {
		if next, ok := take(func(f ReplayFinding) bool { return f.At == finding.At }); ok {
			pairs = append(pairs, [2]ReplayFinding{finding, next})
		} else {
			lost = append(lost, finding)
		}
	}
	return pairs, lost
}

// ReplayRegression is one retained capture this build reads worse.
type ReplayRegression struct {
	Attempt string `json:"attempt"`
	Capture string `json:"capture"`
	Channel string `json:"channel"`
	Kind    string `json:"kind"`
	Detail  string `json:"detail"`
}

// ReplayComparison separates losses, which stop a deploy, from other changes.
type ReplayComparison struct {
	Regressions []ReplayRegression `json:"regressions"`
	Compared    int                `json:"compared"`
	Improved    int                `json:"improved"`
	Changed     int                `json:"changed"`
}

// CompareReplay reports what the new build loses against the last deployed
// build's outcomes for the same captures. A capture the live service imported
// after those outcomes were written is held to what was imported.
func CompareReplay(before, after []ReplayOutcome) ReplayComparison {
	result := ReplayComparison{Regressions: []ReplayRegression{}}
	prior := make(map[string]ReplayOutcome, len(before))
	for _, outcome := range before {
		prior[outcome.Key()] = outcome
	}
	for _, next := range after {
		lose := func(kind, detail string) {
			result.Regressions = append(result.Regressions, ReplayRegression{Attempt: next.Attempt, Capture: next.Capture, Channel: next.Channel, Kind: kind, Detail: detail})
		}
		old, known := prior[next.Key()]
		if next.State == "decoder_panic" && old.State != "decoder_panic" {
			lose("decoder_panic", "was "+old.State)
			continue
		}
		if !known {
			if len(before) > 0 && next.Imported && next.Differs {
				lose("import_lost", "the live service imported findings this build does not read: "+next.State)
			}
			continue
		}
		result.Compared++
		pairs, lost := replayPairs(old.Findings, next.Findings)
		severityLost := replaySeverityLost(pairs)
		switch {
		case old.Proven && !next.Proven:
			lose("unread", old.State+" -> "+next.State)
		case old.Proven && next.Channel == replayAllowance && (old.State != next.State || next.Until < old.Until):
			lose("allowance_changed", strings.TrimSpace(old.State+" "+old.Until)+" -> "+strings.TrimSpace(next.State+" "+next.Until))
		case !old.Proven && next.Proven && next.Channel == replayAllowance && old.State == "allowance_not_proven":
			lose("allowance_unexpected", "no reply was proven before; now "+next.State)
		case len(lost) > 0:
			lose("findings_lost", fmt.Sprintf("%d of %d", len(lost), len(old.Findings)))
		case next.Short && !old.Short:
			lose("import_early", fmt.Sprintf("complete with %d findings before the full review", len(next.Findings)))
		case severityLost > 0:
			lose("severity_lost", fmt.Sprintf("%d of %d", severityLost, len(old.Findings)))
		case old.Processing && !next.Processing && !next.Proven:
			lose("progress_unread", "the review-in-progress notice is no longer read")
		case next.Limits > old.Limits && old.Proven:
			lose("coverage_reduced", fmt.Sprintf("%d -> %d limits", old.Limits, next.Limits))
		case next.Proven && !old.Proven || len(next.Findings) > len(old.Findings) || next.Limits < old.Limits || next.Processing && !old.Processing:
			result.Improved++
		case old.State != next.State || !slices.EqualFunc(old.Findings, next.Findings, func(a, b ReplayFinding) bool { a.Mark, b.Mark = "", ""; return a == b }) || old.Until != next.Until:
			result.Changed++
		}
	}
	return result
}

func replaySeverityLost(pairs [][2]ReplayFinding) int {
	known := func(severity string) bool { return severity != "" && severity != "unknown" }
	lost := 0
	for _, pair := range pairs {
		if known(pair[0].Severity) && !known(pair[1].Severity) {
			lost++
		}
	}
	return lost
}
