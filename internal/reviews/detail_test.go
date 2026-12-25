package reviews

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func largeDetailRun() RunInput {
	run := nativeUndecidedRun("large-retained-source", 100)
	for i := range run.Findings {
		run.Findings[i].Title = strings.Repeat("<", 500)
		run.Findings[i].Detail = strings.Repeat("x", 16<<10)
	}
	return run
}

func largeDetailDecisions(run RunInput, proofLength int) NativeAdjudication {
	input := nativeAdjudicationInput(run)
	for i := range input.Findings {
		finding := &input.Findings[i]
		decideNativeFinding(finding, "accepted")
		finding.DecisionReason = strings.Repeat("<", 2048)
		finding.FixSHA = strings.Repeat("f", 40)
		finding.ProofNote = strings.Repeat("<", proofLength)
		finding.ResolvedAt = "2026-01-01T00:05:00Z"
	}
	return input
}

func TestNativeDetailBudgetRejectsUpdateAtomicallyAndAllowsNearBudgetRead(t *testing.T) {
	f := newAPIFixture(t)
	run := largeDetailRun()
	// The immutable source is small enough for trusted CLI evidence ingestion;
	// adding individually valid, escaped decision/proof text causes the overflow.
	review := reviewprovider.ParsedReview{Outcome: "completed", Complete: true, ReviewedFiles: []string{"source.go"}, ReportedFindings: 100}
	for _, finding := range run.Findings {
		review.Findings = append(review.Findings, reviewprovider.ParsedFinding{Title: finding.Title, Detail: finding.Detail, Severity: finding.Severity, Path: "source.go", StartLine: 1, EndLine: 1})
	}
	source, err := json.Marshal(review)
	if err != nil || len(source)+8192 >= 2<<20 {
		t.Fatalf("source plus envelope allowance must fit capture input: %d, %v", len(source), err)
	}
	prior := mustNativePublish(t, f, NativePublication{Pull: nativePull(1), Run: &run})
	runID := runOpaqueID(f.project, nativeSource, run.SourceRunID)
	var before RunDetailResponse
	beforeBody := nativeRead(t, f, "/runs/"+runID, &before)
	counts := nativeProjectionCounts(t, f)
	oldSnapshot := nativeSnapshotBytes(t, f, prior.ID)
	input := largeDetailDecisions(run, 2048)
	// Demonstrate that the rejected payload really exceeds the encoder budget.
	projected := before
	projected.Findings = append([]FindingView(nil), before.Findings...)
	for i, next := range input.Findings {
		finding := &projected.Findings[i]
		finding.Disposition, finding.DecisionReason, finding.Actor, finding.DecidedAt = next.Disposition, next.DecisionReason, next.Actor, next.DecidedAt
		finding.FixSHA, finding.ProofNote, finding.ResolvedAt = next.FixSHA, next.ProofNote, next.ResolvedAt
	}
	encoded, err := json.Marshal(projected)
	if err != nil || len(encoded)+1 <= maxRunDetailBytes {
		t.Fatal("regression payload did not exceed detail budget", len(encoded), err)
	}
	_, _, err = applyNativeAdjudication(f, input)
	nativeErrorCode(t, err, "workspace_capacity")
	if !reflect.DeepEqual(counts, nativeProjectionCounts(t, f)) || oldSnapshot != nativeSnapshotBytes(t, f, prior.ID) {
		t.Fatal("rejected update changed retained rows")
	}
	var after RunDetailResponse
	if afterBody := nativeRead(t, f, "/runs/"+runID, &after); !bytes.Equal(beforeBody, afterBody) {
		t.Fatal("rejected update changed current pointer or source")
	}

	// A nearby valid result still fits without truncation or a larger read cap.
	near := largeDetailDecisions(run, 1630)
	receipt, changed, err := applyNativeAdjudication(f, near)
	if err != nil || !changed || receipt.Revision != prior.Revision+1 {
		t.Fatal("near-budget update failed", receipt, changed, err)
	}
	body := nativeRead(t, f, "/runs/"+runID, &after)
	if len(body) > maxRunDetailBytes || len(body) < maxRunDetailBytes-(maxRunDetailBytes/100) || body[len(body)-1] != '\n' {
		t.Fatalf("expected full response within 1%% of budget, including newline: %d", len(body))
	}
	if after.Run.Fixed != 100 || after.Run.Accepted != 100 || len(after.Findings) != 100 {
		t.Fatal("near-budget detail was truncated")
	}
	for i, finding := range after.Findings {
		if finding.Title != run.Findings[i].Title || finding.Detail != run.Findings[i].Detail || finding.ProofNote != near.Findings[i].ProofNote || finding.DecisionReason != near.Findings[i].DecisionReason {
			t.Fatal("near-budget bytes were changed")
		}
	}
	if oldSnapshot != nativeSnapshotBytes(t, f, prior.ID) {
		t.Fatal("successful update rewrote old snapshot")
	}
}

func TestNativeDetailBudgetRejectsInitialPublicationAtomically(t *testing.T) {
	f := newAPIFixture(t)
	f.observe(t, reviewRequest(0, []PullInput{nativePull(2)}), "retained-import")
	var queue QueueResponse
	beforeBody := nativeRead(t, f, "/queue", &queue)
	oldSnapshot := nativeSnapshotBytes(t, f, queue.SnapshotID)
	counts := nativeProjectionCounts(t, f)
	run := largeDetailRun()
	input := largeDetailDecisions(run, 2048)
	run.Accepted, run.Finalized = 100, true
	for i, next := range input.Findings {
		finding := &run.Findings[i]
		finding.Disposition, finding.DecisionReason, finding.Actor, finding.DecidedAt = next.Disposition, next.DecisionReason, next.Actor, next.DecidedAt
		finding.FixSHA, finding.ProofNote, finding.ResolvedAt = next.FixSHA, next.ProofNote, next.ResolvedAt
	}
	pull := nativePull(1)
	pull.Runs = []RunInput{run}
	request := reviewRequest(queue.Revision, []PullInput{pull})
	request.Source = nativeSource
	if err := validateObservation(&request); err != nil {
		t.Fatal("oversized publication must satisfy individual field limits", err)
	}
	_, err := nativePublish(f, NativePublication{Pull: nativePull(1), Run: &run})
	nativeErrorCode(t, err, "workspace_capacity")
	if !reflect.DeepEqual(counts, nativeProjectionCounts(t, f)) || oldSnapshot != nativeSnapshotBytes(t, f, queue.SnapshotID) {
		t.Fatal("rejected publication changed retained rows")
	}
	if afterBody := nativeRead(t, f, "/queue", &queue); !bytes.Equal(beforeBody, afterBody) {
		t.Fatal("rejected publication moved current snapshot")
	}
	w := f.call(http.MethodGet, "/api/v1/projects/"+f.project+"/reviews/runs/"+runOpaqueID(f.project, nativeSource, run.SourceRunID), f.readToken, "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatal("rejected run became visible", w.Code)
	}
}

func TestRunDetailBudgetMatchesHTTPEncoding(t *testing.T) {
	response := RunDetailResponse{Findings: []FindingView{{Finding: Finding{Title: "<>&\u2028"}}}}
	size, err := encodedRunDetailSize(response)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	core.WriteJSON(w, http.StatusOK, response)
	if size != w.Body.Len() || w.Body.Bytes()[w.Body.Len()-1] != '\n' {
		t.Fatalf("budget must include exact HTTP escaping and final newline: measured %d, sent %d", size, w.Body.Len())
	}
}

func TestRunDetailKeepsCanonicalBudgetWithOptionalTiming(t *testing.T) {
	f := newAPIFixture(t)
	initial := reviewRequest(0, []PullInput{nativePull(1)})
	historyObservationPost(t, f, initial, "detail-display-budget")
	externalInit(t, f)

	detailHTTP := func(run RunInput, display bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, importBase(f)+"/runs/"+ExternalHostedRunID(f.project, run.SourceRunID), nil)
		r.Header.Set("Authorization", "Bearer "+f.readToken)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		if display {
			r.URL.RawQuery = "view=display"
			r.Header.Set(displayStartHeader, "v2")
		}
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		return w
	}
	recordRequest := func(run RunInput) {
		t.Helper()
		finish, err := time.Parse(time.RFC3339Nano, run.FinishedAt)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := RecordExternalHostedRequestTime(ctx, tx, f.project, 701, 1, run.HeadSHA, run.SourceRunID, finish.Add(-time.Second).Format(time.RFC3339Nano), run.FinishedAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	small := externalRun(1)
	small.Findings[0].Severity = "unknown"
	small.Findings[0].Detail = "_Major_"
	externalMustPublish(t, f, small)
	recordRequest(small)
	smallResponse := detailHTTP(small, true)
	if smallResponse.Code != http.StatusOK ||
		!bytes.Contains(smallResponse.Body.Bytes(), []byte(`"display_severity":"high"`)) {
		t.Fatalf("ordinary display lost finding severity: %d %s", smallResponse.Code, smallResponse.Body.String())
	}

	var smallDetail RunDetailResponse
	if err := json.Unmarshal(smallResponse.Body.Bytes(), &smallDetail); err != nil {
		t.Fatal(err)
	}
	// The HTTP handler may legitimately skip this lookup under load. Check
	// successful enrichment independently of its short optional deadline.
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(displayStartHeader, "v2")
	runs := []RunSummary{summarizeRun(f.project, externalHostedSource, 1, small)}
	if err := attachRunDisplay(displayTimingContext(ctx, request), tx, f.project, smallDetail.SnapshotID, runs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	finished, err := time.Parse(time.RFC3339Nano, small.FinishedAt)
	if err != nil {
		t.Fatal(err)
	}
	wantRequest := finished.Add(-time.Second).Format(time.RFC3339Nano)
	if runs[0].DisplayRequestAt != wantRequest || runs[0].CurrentAccepted == nil || *runs[0].CurrentAccepted != 0 {
		t.Fatalf("ordinary enrichment lost request time or accepted count: %+v (want request time %q and accepted count 0)", runs[0], wantRequest)
	}

	run := externalNearDetailLimit(t)
	// Size the trusted source against the canonical output, not its input
	// envelope. IDs have a fixed width; RFC3339Nano UTC is at most 30
	// bytes. A shorter recorded time only increases the small reserve.
	r := RunDetailResponse{
		ProjectID: f.project, Revision: 3, SnapshotID: core.NewID("review_snapshot"),
		Source: externalHostedSource, ObservedAt: initial.ObservedAt,
		RecordedAt: strings.Repeat("x", 30), PullNumber: 1,
		Run: summarizeRun(f.project, externalHostedSource, 1, run),
	}
	for i := range run.Findings {
		run.Findings[i].Detail = ""
		r.Findings = append(r.Findings, FindingView{Finding: run.Findings[i]})
	}
	size, err := encodedRunDetailSize(r)
	if err != nil {
		t.Fatal(err)
	}
	// The detail field is always encoded. Escape '<' to fill the wire
	// budget without using source strings near their individual limits.
	padding := maxRunDetailBytes - 2 - size
	for i := range run.Findings {
		part := padding / len(run.Findings)
		if i < padding%len(run.Findings) {
			part++
		}
		run.Findings[i].Detail = strings.Repeat("<", part/6) + strings.Repeat("x", part%6)
	}
	externalMustPublish(t, f, run)
	recordRequest(run)

	canonical := detailHTTP(run, false)
	if canonical.Code != http.StatusOK || canonical.Body.Len() > maxRunDetailBytes ||
		canonical.Body.Len() < maxRunDetailBytes-15 {
		t.Fatalf("fixture must retain a canonical body near the wire cap: %d (%d bytes)", canonical.Code, canonical.Body.Len())
	}
	display := detailHTTP(run, true)
	if display.Code != http.StatusOK || !bytes.Equal(display.Body.Bytes(), canonical.Body.Bytes()) {
		t.Fatalf("optional display data made canonical response unreadable or changed it: %d (%d bytes)", display.Code, display.Body.Len())
	}
}

func TestRunDetailPagesPinSnapshotAndKeepCanonicalTotals(t *testing.T) {
	f := newAPIFixture(t)
	run := nativeUndecidedRun("paged-retained", 5)
	prior := mustNativePublish(t, f, NativePublication{Pull: nativePull(1), Run: &run})
	id := runOpaqueID(f.project, nativeSource, run.SourceRunID)
	route := "/runs/" + id
	var first, emptyCursor, second, last, full RunDetailResponse
	nativeRead(t, f, route+"?page=true&limit=2", &first)
	nativeRead(t, f, route+"?page=true&limit=2&cursor=", &emptyCursor)
	if !reflect.DeepEqual(emptyCursor, first) {
		t.Fatal("explicit empty cursor did not return the same first page")
	}
	if first.SnapshotID != prior.ID || first.Cursor == "" || len(first.Findings) != 2 || first.Run.Found != 5 || !first.Run.Complete {
		t.Fatal(first)
	}
	other := nativeUndecidedRun("unrelated-retained", 1)
	next := mustNativePublish(t, f, NativePublication{Pull: nativePull(2), Run: &other})
	if next.ID == prior.ID {
		t.Fatal("fixture did not advance snapshot")
	}
	nativeRead(t, f, route+"?page=true&limit=2&cursor="+url.QueryEscape(first.Cursor), &second)
	nativeRead(t, f, route+"?page=true&limit=2&cursor="+url.QueryEscape(second.Cursor), &last)
	nativeRead(t, f, route+"?snapshot="+prior.ID, &full)
	combined := append(append(append([]FindingView{}, first.Findings...), second.Findings...), last.Findings...)
	if !reflect.DeepEqual(first.Run, second.Run) || !reflect.DeepEqual(last.Run, full.Run) || first.SnapshotID != second.SnapshotID || first.SnapshotID != last.SnapshotID || last.Cursor != "" || !reflect.DeepEqual(combined, full.Findings) || full.Cursor != "" {
		t.Fatalf("paged inventory does not match source: %d vs %d", len(combined), len(full.Findings))
	}
	for _, bad := range []string{
		route + "?page=true&limit=3&cursor=" + url.QueryEscape(first.Cursor),
		route + "?page=true&limit=2&snapshot=" + next.ID + "&cursor=" + url.QueryEscape(first.Cursor),
		route + "?cursor=" + url.QueryEscape(first.Cursor),
		route + "?cursor=",
		route + "?page=true&limit=2&cursor=not-a-cursor",
		route + "?page=true&limit=2&cursor=&cursor=" + url.QueryEscape(first.Cursor),
		route + "?page=true&view=display",
		"/runs/" + runOpaqueID(f.project, nativeSource, other.SourceRunID) + "?page=true&limit=2&cursor=" + url.QueryEscape(first.Cursor),
	} {
		w := f.call(http.MethodGet, "/api/v1/projects/"+f.project+"/reviews"+bad, f.readToken, "", nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("wrong cursor/query accepted: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestRunDetailPageReservesCursorBytes(t *testing.T) {
	f := newAPIFixture(t)
	scope := core.Scope{ProjectID: f.project, PrincipalID: "fixture-reader"}
	run := nativeUndecidedRun("paged-cursor-budget", 100)
	full := RunDetailResponse{
		ProjectID: f.project, SnapshotID: core.NewID("review_snapshot"),
		Run: summarizeRun(f.project, nativeSource, 1, run),
	}
	for _, finding := range run.Findings {
		full.Findings = append(full.Findings, FindingView{Finding: finding})
	}
	size := func(response RunDetailResponse) int {
		t.Helper()
		n, err := encodedRunDetailSize(response)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Size an otherwise ordinary retained response to fit in the canonical
	// encoding. The shorter final finding remains available on the next page.
	remaining := maxRunDetailBytes - size(full)
	for i := range full.Findings[:99] {
		n := remaining / (99 - i)
		full.Findings[i].Detail += strings.Repeat("<", n/6) + strings.Repeat("x", n%6)
		remaining -= n
	}

	id := runOpaqueID(f.project, nativeSource, run.SourceRunID)
	q := url.Values{"page": {"true"}, "limit": {"99"}}
	page, _, _, err := selectRunDetailPage(f.store, scope, q, id)
	if err != nil {
		t.Fatal(err)
	}
	prefix := full
	prefix.Findings = full.Findings[:99]
	withoutCursor := size(prefix)
	prefix.Cursor = f.store.Cursor(scope, page.filter, encodePosition(full.SnapshotID, 98))
	if size(full) > maxRunDetailBytes || withoutCursor > maxRunDetailBytes || size(prefix) <= maxRunDetailBytes {
		t.Fatalf("fixture did not isolate cursor overhead: full=%d, prefix=%d, with cursor=%d", size(full), withoutCursor, size(prefix))
	}
	first, err := page.pack(f.store, scope, full, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Findings) == 0 || len(first.Findings) >= 99 || first.Cursor == "" || size(first) > maxRunDetailBytes {
		t.Fatalf("invalid first page: count=%d, cursor=%t, bytes=%d", len(first.Findings), first.Cursor != "", size(first))
	}
	q.Set("cursor", first.Cursor)
	nextPage, snapshot, start, err := selectRunDetailPage(f.store, scope, q, id)
	if err != nil || snapshot != full.SnapshotID || start != len(first.Findings) {
		t.Fatalf("continuation did not preserve page boundary: snapshot=%q, start=%d, err=%v", snapshot, start, err)
	}
	last, err := nextPage.pack(f.store, scope, full, start)
	if err != nil {
		t.Fatal(err)
	}
	combined := append(append([]FindingView{}, first.Findings...), last.Findings...)
	if last.Cursor != "" || size(last) > maxRunDetailBytes || !reflect.DeepEqual(combined, full.Findings) {
		t.Fatalf("continuation lost findings or exceeded the byte budget: count=%d, bytes=%d", len(combined), size(last))
	}
}
