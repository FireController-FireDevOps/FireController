package reviewruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A replayRecording is one real CodeRabbit exchange, scrubbed of its content:
// every version of each comment, review and inline root, and which of them each
// recorded poll returned. docs/review-replay.md explains how to add one.
type replayRecording struct {
	Note      string                         `json:"note"`
	QueryAt   time.Time                      `json:"query_at"`
	TriggerAt time.Time                      `json:"trigger_at,omitzero"`
	QueryID   int64                          `json:"query_id"`
	TriggerID int64                          `json:"trigger_id,omitempty"`
	Check     *replayCheck                   `json:"check,omitempty"`
	Comments  []reviewprovider.IssueComment  `json:"comments"`
	Reviews   []reviewprovider.HostedReview  `json:"reviews"`
	Roots     []reviewprovider.ReviewComment `json:"roots"`
	Frames    []replayFrame                  `json:"frames"`
	Expect    replayExpectation              `json:"expect"`
}

type replayCheck struct {
	ID         int64     `json:"id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	Conclusion string    `json:"conclusion,omitempty"`
}

type replayFrame struct {
	At       time.Time `json:"at"`
	Comments []int     `json:"comments"`
	Reviews  []int     `json:"reviews,omitempty"`
	Roots    []int     `json:"roots,omitempty"`
}

// replayExpectation is the lane's whole visible course and what it imported.
type replayExpectation struct {
	Course []string `json:"course"`
	// Reading records that CodeRabbit's in-progress notice was recognised.
	Reading  bool                    `json:"reading,omitempty"`
	Findings []replayExpectedFinding `json:"findings"`
	Limits   []string                `json:"limits,omitempty"`
}

type replayExpectedFinding struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	Line     int64  `json:"line,omitempty"`
	Title    string `json:"title"`
}

const (
	replayPosterID = 10
	replayBotID    = 20

	replayPosterLogin = "synthetic-poster"
)

// recordedHostedProvider answers each read with what GitHub returned at that
// point of the recording. The recorded query and trigger come into being when
// the driver posts them.
type recordedHostedProvider struct {
	*cliDriverReader
	t          *testing.T
	recording  replayRecording
	shift      time.Duration
	queried    bool
	triggered  bool
	queryPosts int
	posts      int
}

func (p *recordedHostedProvider) CurrentActor(ctx context.Context) (reviewprovider.Author, error) {
	return reviewprovider.Author{ID: replayPosterID, Login: replayPosterLogin, Kind: "User"}, ctx.Err()
}

func (p *recordedHostedProvider) live(at time.Time) time.Time { return at.Add(p.shift) }

// wait polls when the recording did until it reaches the recorded trigger.
func (p *recordedHostedProvider) wait(ctx context.Context, delay time.Duration) error {
	for _, frame := range p.recording.Frames {
		at := p.live(frame.At)
		if p.queried && at.After(time.Now()) {
			if frame.At.Before(p.recording.TriggerAt) {
				delay = time.Until(at)
			}
			break
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

func (p *recordedHostedProvider) PostIssueComment(ctx context.Context, _ string, _ int64, body string) (reviewprovider.IssueComment, error) {
	id := p.recording.QueryID
	if strings.HasPrefix(body, "@coderabbitai rate limit\n\n") {
		p.queryPosts++
		// GitHub stamps whole seconds.
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
		p.shift, p.queried = time.Now().UTC().Sub(p.recording.QueryAt), true
	} else {
		p.posts++
		if p.recording.TriggerID == 0 {
			p.t.Fatal("the driver requested a review the recording never had")
		}
		id = p.recording.TriggerID
		time.Sleep(time.Until(p.live(p.recording.TriggerAt)))
		p.triggered = true
	}
	at := time.Now().UTC().Truncate(time.Second)
	comment := reviewprovider.IssueComment{ID: id, Body: body, CreatedAt: at, UpdatedAt: at}
	comment.Author, _ = p.CurrentActor(ctx)
	return comment, ctx.Err()
}

func (p *recordedHostedProvider) snapshot() reviewprovider.HostedPublicationSnapshot {
	now := time.Now().UTC()
	s := reviewprovider.HostedPublicationSnapshot{Complete: true, ObservedAt: now, IssueComments: []reviewprovider.IssueComment{}, Reviews: []reviewprovider.HostedReview{}, ReviewComments: []reviewprovider.ReviewComment{}}
	var frame replayFrame
	for _, next := range p.recording.Frames {
		if !p.queried || p.live(next.At).After(now) {
			break
		}
		frame = next
	}
	present := map[int64]bool{}
	for _, i := range frame.Comments {
		c := p.recording.Comments[i]
		if c.ID == p.recording.TriggerID && !p.triggered {
			continue
		}
		c.CreatedAt, c.UpdatedAt = p.live(c.CreatedAt), p.live(c.UpdatedAt)
		present[c.ID] = true
		s.IssueComments = append(s.IssueComments, c)
	}
	// A poll between two recorded frames already sees the driver's own posts.
	for _, c := range p.recording.Comments {
		if !present[c.ID] && (c.ID == p.recording.QueryID && p.queried || c.ID == p.recording.TriggerID && p.triggered) {
			c.CreatedAt, c.UpdatedAt = p.live(c.CreatedAt), p.live(c.UpdatedAt)
			present[c.ID] = true
			s.IssueComments = append(s.IssueComments, c)
		}
	}
	for _, i := range frame.Reviews {
		r := p.recording.Reviews[i]
		r.SubmittedAt = p.live(r.SubmittedAt)
		s.Reviews = append(s.Reviews, r)
	}
	for _, i := range frame.Roots {
		r := p.recording.Roots[i]
		r.CreatedAt, r.UpdatedAt = p.live(r.CreatedAt), p.live(r.UpdatedAt)
		s.ReviewComments = append(s.ReviewComments, r)
	}
	return s
}

func (p *recordedHostedProvider) IssueComments(ctx context.Context, _ string, _ int64) ([]reviewprovider.IssueComment, error) {
	return p.snapshot().IssueComments, ctx.Err()
}

func (p *recordedHostedProvider) ObserveHosted(ctx context.Context, _ string, _ int64) (reviewprovider.HostedPublicationSnapshot, error) {
	return p.snapshot(), ctx.Err()
}

func (p *recordedHostedProvider) ObserveHostedActivity(ctx context.Context, _, _ string, selector reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error) {
	now := time.Now().UTC()
	activity := reviewprovider.HostedActivity{State: "idle", ObservedAt: now}
	if check := p.recording.Check; check != nil && !selector.TriggerAt.IsZero() && !p.live(check.StartedAt).After(now) {
		activity.SourceID, activity.StartedAt, activity.State, activity.CheckStatus = check.ID, p.live(check.StartedAt), "active", "in_progress"
		if !check.FinishedAt.IsZero() && !p.live(check.FinishedAt).After(now) {
			activity.State, activity.CheckStatus, activity.CompletedAt, activity.Conclusion = "idle", "completed", p.live(check.FinishedAt), check.Conclusion
		}
	}
	return activity, ctx.Err()
}

func replayRecordingFixture(t *testing.T) (*hostedDriverFixture, *recordedHostedProvider) {
	t.Helper()
	f := newHostedDriverFixture(t)
	provider := &recordedHostedProvider{cliDriverReader: f.reader, t: t}
	var err error
	f.hosted, err = NewHostedDriver(f.store, f.engine, f.capability, f.manager, f.hostedCaptures, provider)
	if err != nil {
		t.Fatal(err)
	}
	f.hosted.fetch = f.driver.fetch
	f.hosted.wait = provider.wait
	return f, provider
}

// runRecording runs one recording through the ordinary driver: allowance
// query, baseline, trigger, then one recovery pass at each recorded poll.
func runRecording(t *testing.T, raw []byte) replayExpectation {
	t.Helper()
	f, provider := replayRecordingFixture(t)
	return runRecordingOn(t, f, provider, raw)
}

func runRecordingOn(t *testing.T, f *hostedDriverFixture, provider *recordedHostedProvider, raw []byte) replayExpectation {
	t.Helper()
	op, attempt, configuration := f.startHosted(t)
	replace := []string{"{{operation}}", op.ID, "{{attempt}}", attempt.ID, "{{head}}", f.headSHA, "{{base}}", f.baseSHA}
	for length := 5; length < 40; length++ {
		replace = append(replace, fmt.Sprintf("{{head:%d}}", length), f.headSHA[:length], fmt.Sprintf("{{base:%d}}", length), f.baseSHA[:length])
	}
	text := strings.NewReplacer(replace...).Replace(string(raw))
	if err := json.Unmarshal([]byte(text), &provider.recording); err != nil {
		t.Fatal(err)
	}
	result := replayExpectation{Course: []string{}, Findings: []replayExpectedFinding{}}
	step := func(state, reason string) {
		if entry := strings.TrimSpace(state + " " + reason); len(result.Course) == 0 || result.Course[len(result.Course)-1] != entry {
			result.Course = append(result.Course, entry)
		}
	}
	prepared, err := f.hosted.Prepare(t.Context(), op, configuration, attempt)
	if err != nil {
		var held *core.Error
		if !errors.As(err, &held) {
			t.Fatal("prepare", err)
		}
		reason := held.Code
		if details, ok := held.Details.(map[string]string); ok {
			reason = details["reason"]
		}
		step("held", reason)
		return result
	}
	attempt, err = f.engine.Admit(t.Context(), f.project, attempt.ID, attempt.Revision, prepared.Anchor, prepared.Intent)
	if err != nil {
		t.Fatal("admit", err)
	}
	dispatched, err := f.hosted.Dispatch(t.Context(), op, attempt, f.callback(t, &attempt))
	if err != nil {
		t.Fatal("dispatch", err)
	}
	step(dispatched.State, dispatched.Reason)
	attempt, err = f.engine.Advance(t.Context(), f.project, attempt.ID, attempt.Revision, dispatched.State, dispatched.Reason, dispatched.ExternalID)
	if err != nil {
		t.Fatal("settle dispatch", err)
	}
	state := attempt.State
	for _, frame := range provider.recording.Frames {
		if state != "active" && state != "uncertain" {
			break
		}
		at := provider.live(frame.At)
		if !at.After(time.Now()) {
			continue
		}
		time.Sleep(time.Until(at))
		recovered, err := RecoverHosted(t.Context(), f.hosted.recoveryReader(), f.hostedCaptures, f.engine, f.project, attempt.ID, f.capability.ID, reviewprovider.Author{ID: replayPosterID, Login: replayPosterLogin, Kind: "User"}, f.hosted.providerActor())
		if err != nil {
			t.Fatal("recover", recovered, err)
		}
		state = recovered.State
		step(recovered.State, recovered.Reason)
	}
	if provider.queryPosts != 1 || provider.posts > 1 {
		t.Fatal("replay posted again", provider.queryPosts, provider.posts)
	}
	var body string
	if f.store.DB().QueryRow(`SELECT body_json FROM review_activity_evidence WHERE attempt_id=?`, attempt.ID).Scan(&body) == nil {
		result.Reading = strings.Contains(body, `"hosted_processing_observed"`)
	}
	if f.store.DB().QueryRow(`SELECT body_json FROM review_execution_evidence WHERE attempt_id=?`, attempt.ID).Scan(&body) == nil {
		var evidence reviewexec.ReviewEvidence
		if err := json.Unmarshal([]byte(body), &evidence); err != nil {
			t.Fatal(err)
		}
		result.Limits = evidence.Capture.Review.CoverageLimits
		for i, finding := range evidence.Capture.Review.Findings {
			result.Findings = append(result.Findings, replayExpectedFinding{Kind: evidence.Capture.Hosted.Sources[i].Kind, Severity: finding.Severity, Path: finding.Path, Line: finding.StartLine, Title: finding.Title})
		}
	}
	return result
}

// TestRecordedReviewsReplay holds each build to how real past exchanges must
// end. A failure means the controller now handles that exchange differently.
func TestRecordedReviewsReplay(t *testing.T) {
	for path, recording := range replayRecordings(t) {
		t.Run(strings.TrimSuffix(filepath.Base(path), ".json"), func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				if got := runRecording(t, raw); !reflect.DeepEqual(got, recording.Expect) {
					gotJSON, _ := json.MarshalIndent(got, "", " ")
					wantJSON, _ := json.MarshalIndent(recording.Expect, "", " ")
					t.Fatalf("%s\nnow:\n%s\nrecorded:\n%s", recording.Note, gotJSON, wantJSON)
				}
			})
		})
	}
}

// replayWordList holds every real word the recordings keep: the provider
// reader's own vocabulary and CodeRabbit's template text. A recording made by
// hand, or a scrubber that let reviewed content through, adds words to it.
const replayWordList = "testdata/replay/words.txt"

var (
	replayWord     = regexp.MustCompile(`[\p{L}\p{N}]+`)
	replayInvented = regexp.MustCompile(`^(?:z[a-p]{7}|[0-9]+|[0-9a-f]*[0-9][0-9a-f]*)$`)
)

func replayWords(text string) []string { return replayWord.FindAllString(text, -1) }

// words are the recording's words that the scrubber didn't make up.
func (r replayRecording) words() []string {
	texts := []string{}
	for _, c := range r.Comments {
		texts = append(texts, c.Body, c.Author.Login)
	}
	for _, c := range r.Reviews {
		texts = append(texts, c.Body, c.Author.Login, c.HeadSHA)
	}
	for _, c := range r.Roots {
		texts = append(texts, c.Body, c.Author.Login, c.Path, c.HeadSHA, c.OriginalHeadSHA)
	}
	for _, f := range r.Expect.Findings {
		texts = append(texts, f.Title, f.Path)
	}
	texts = append(texts, r.Expect.Limits...)
	words := map[string]bool{}
	for _, word := range replayWords(strings.ToLower(strings.Join(texts, "\n"))) {
		if !replayInvented.MatchString(word) {
			words[word] = true
		}
	}
	return slices.Sorted(maps.Keys(words))
}

func replayKnownWords(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(replayWordList)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	words := map[string]bool{}
	for _, word := range strings.Fields(string(raw)) {
		words[word] = true
	}
	return words
}

func TestRecordedReviewsHoldNoReviewedText(t *testing.T) {
	known := replayKnownWords(t)
	for path, recording := range replayRecordings(t) {
		for _, word := range recording.words() {
			if !known[word] {
				t.Errorf("%s keeps the word %q: record it with TestRecordReviewReplay (docs/review-replay.md)", path, word)
			}
		}
	}
}

func replayRecordings(t *testing.T) map[string]replayRecording {
	t.Helper()
	paths, err := filepath.Glob("testdata/replay/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no recordings", err)
	}
	recordings := map[string]replayRecording{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recording replayRecording
		if err := json.Unmarshal(raw, &recording); err != nil {
			t.Fatal(path, err)
		}
		recordings[path] = recording
	}
	return recordings
}
