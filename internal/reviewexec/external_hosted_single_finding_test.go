package reviewexec

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestExternalHostedSettlementKeepsOneFullPageFinding(t *testing.T) {
	// Use the same recorded timestamp width for every admission attempt so
	// the boundary test measures the added byte in the finding.
	synctest.Test(t, testExternalHostedSettlementKeepsOneFullPageFinding)
}

func testExternalHostedSettlementKeepsOneFullPageFinding(t *testing.T) {
	f := attemptProjectionFixture(t, false)
	pull := projectionPull(2)
	basePath := "/api/v1/projects/" + attemptProject + "/reviews"
	initial := reviews.ObservationRequest{
		ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "imported-history",
		ObservedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), Queue: []reviews.PullInput{pull},
	}
	if receipt := f.request("POST", basePath+"/observations", f.admin, "initial-workspace", encoded(initial)); receipt.Code != http.StatusCreated {
		t.Fatalf("initial history failed with HTTP %d: %s", receipt.Code, receipt.Body)
	}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := reviews.InitializeExternalHostedFrontier(ctx, tx, attemptProject, 801, pull.Number)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	finished := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	run := reviews.RunInput{
		SourceRunID: "publication:aaaaaaaa-2222-2222-2222-222222222222",
		HeadSHA:     pull.HeadSHA, Channel: "hosted", Scope: "external publication", Outcome: "completed",
		Complete: true, Attributable: true, StartedAt: finished, FinishedAt: finished,
		Found: 1, Findings: []reviews.Finding{{
			SourceFindingID: "original-finding", Title: "Original finding", Severity: "medium",
			Disposition: "unadjudicated", Detail: "x",
		}},
	}
	scope := core.Scope{ProjectID: attemptProject, PrincipalID: "service-lifecycle-sync"}
	publish := func(run reviews.RunInput) error {
		t.Helper()
		return f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, changed, err := reviews.PublishExternalHosted(ctx, tx, scope, 801, 2, []reviews.RunInput{run})
			if err == nil && !changed {
				t.Fatal("original Hosted capture was not retained")
			}
			return err
		})
	}
	if err := publish(run); err != nil {
		t.Fatal(err)
	}
	smallID := reviews.ExternalHostedRunID(attemptProject, run.SourceRunID)
	body := projectionRead(t, f, "/runs/"+smallID, &reviews.RunDetailResponse{})
	const maxBytes = 4 << 20
	remaining := maxBytes - len(body) + len(run.Findings[0].Detail)
	// Each '<' uses six bytes in the original response encoding.
	run.Findings[0].Detail = strings.Repeat("<", remaining/6) + strings.Repeat("x", remaining%6)
	run.SourceRunID = "publication:bbbbbbbb-2222-2222-2222-222222222222"
	run.Findings[0].Detail += "x"
	var capacity *core.Error
	if err := publish(run); !errors.As(err, &capacity) || capacity.Code != "workspace_capacity" {
		t.Fatalf("source one byte over the detail limit should be refused, got %v", err)
	}
	if unchanged := projectionRead(t, f, "/runs/"+smallID, &reviews.RunDetailResponse{}); !bytes.Equal(unchanged, body) {
		t.Fatal("refused source capture changed the current snapshot")
	}
	run.Findings[0].Detail = strings.TrimSuffix(run.Findings[0].Detail, "x")
	if err := publish(run); err != nil {
		t.Fatalf("exact-fit source capture was refused: %v", err)
	}
	id := reviews.ExternalHostedRunID(attemptProject, run.SourceRunID)
	detailPath := "/runs/" + id
	var original reviews.RunDetailResponse
	originalBody := projectionRead(t, f, detailPath, &original)
	if len(originalBody) != maxBytes {
		t.Fatalf("expected exact-fit initial response, got %d bytes", len(originalBody))
	}
	noCredit := false
	decision := ExternalHostedDecision{
		FindingID: "original-finding", Disposition: "accepted", Reason: strings.Repeat("<", 2048),
		FixSHA: strings.Repeat("c", 40), ProofNote: strings.Repeat(">", 2048),
	}
	request := encoded(ExternalHostedSettlement{CountRound: &noCredit, Runs: []ExternalHostedSelectedRun{{
		RunID: id, Findings: []ExternalHostedDecision{decision},
	}}})
	path := basePath + "/external-hosted/2/settlement"
	receipt := f.request("POST", path, f.writer, "settle-one-full-page", request)
	if receipt.Code != http.StatusOK {
		t.Fatalf("settlement failed with HTTP %d: %s", receipt.Code, receipt.Body)
	}
	var settled reviews.RunDetailResponse
	full := projectionRead(t, f, detailPath+"?page=true&view=display", &settled)
	if len(full) > maxBytes || settled.Cursor != "" || !settled.Run.Finalized ||
		settled.Run.Accepted != 1 || settled.Run.Fixed != 1 || len(settled.Findings) != 1 {
		t.Fatal("settled response must be one bounded, finalized page")
	}
	got := settled.Findings[0].Finding
	want := run.Findings[0]
	want.Disposition, want.DecisionReason, want.FixSHA, want.ProofNote = decision.Disposition, decision.Reason, decision.FixSHA, decision.ProofNote
	want.Actor, want.DecidedAt, want.ResolvedAt = got.Actor, got.DecidedAt, got.ResolvedAt
	if !reflect.DeepEqual(got, want) || got.Actor == "" || got.DecidedAt == "" || got.ResolvedAt == "" {
		t.Fatal("bounded settled detail lost original finding or settlement proof")
	}
	if prior := projectionRead(t, f, detailPath+"?snapshot="+original.SnapshotID, &reviews.RunDetailResponse{}); !bytes.Equal(originalBody, prior) {
		t.Fatal("settlement rewrote the original snapshot")
	}
	replay := f.request("POST", path, f.writer, "settle-one-full-page", request)
	if replay.Code != http.StatusOK || !bytes.Equal(receipt.Body.Bytes(), replay.Body.Bytes()) {
		t.Fatal("settlement replay changed the receipt")
	}
}
