package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestHostedOldRunningCheckEndsAfterNewerImportedReview(t *testing.T) {
	for _, tc := range []struct {
		name                                                string
		oldID, newID                                        int64
		oldStart, requested, newStart, published, completed string
		sameHead                                            bool
	}{
		{"PR 173 same head", 150944546255, 150968086711, "05:20:00", "06:48:42", "06:48:55", "07:05:24", "07:05:40", true},
		{"PR 174 moved head", 150976203550, 150999706536, "07:18:53", "08:42:52", "08:43:12", "08:53:58", "08:54:07", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := func(clock string) time.Time {
				v, err := time.Parse(time.RFC3339, "2026-12-13T"+clock+"Z")
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			f, a, _ := pendingHostedSettlementFixture(t, 3)
			if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
				t.Fatal(err)
			}
			registerNewerReviewProjection(f)
			pull := projectionPull(2)
			pull.HeadSHA = a.Anchor.CandidateSHA
			response := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "newer-review-metadata", encoded(reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: a.Anchor.RepositoryID, Source: "synthetic-metadata", ObservedAt: stamp(), Queue: []reviews.PullInput{pull}}))
			if response.Code != 201 {
				t.Fatal(response.Code, response.Body.String())
			}
			old := ActivityEvidence{AttemptID: a.ID, HeadSHA: a.Anchor.CandidateSHA, Kind: "hosted_check_observed", ObservedAt: stamp(), TriggerID: a.ExternalID, CheckRunID: tc.oldID, CheckStartedAt: at(tc.oldStart).Format(time.RFC3339)}
			if err := f.e.RecordActivityEvidence(t.Context(), a.ProjectID, a.ID, old); err != nil {
				t.Fatal(err)
			}
			body := hostedSettlementBody(a)
			body["external_action_stopped"] = false
			if r := hostedSettlementCall(t, f, a, "abandon-before-newer-review", body); r.Code != 200 {
				t.Fatal(r.Code, r.Body.String())
			}
			a.State, a.Revision = "cancelled", a.Revision+1
			head := a.Anchor.CandidateSHA
			if !tc.sameHead {
				head = strings.Repeat("b", 40)
			}
			requested := at(tc.requested)
			publicationTime := at(tc.published)
			evidenceID := issueHostedReplacement(t, f, head, requested, publicationTime)()
			read := func() []HostedReviewPublication {
				t.Helper()
				v, err := f.e.NewerHostedPublications(t.Context(), a, at(tc.oldStart))
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			if v := read(); len(v) != 0 {
				t.Fatalf("unimported evidence authorized settlement: %+v", v)
			}
			if _, err := f.e.PublishEvidence(t.Context(), a.ProjectID, evidenceID, nil); err != nil {
				t.Fatal(err)
			}
			v := read()
			if len(v) != 1 || v[0].HeadSHA != head || !v[0].PublishedAt.Equal(publicationTime) {
				t.Fatalf("wrong publication: %+v", v)
			}
			check := reviewprovider.HostedActivity{State: "idle", CheckStatus: "completed", SourceID: tc.newID, StartedAt: at(tc.newStart), CompletedAt: at(tc.completed), ObservedAt: at(tc.completed).Add(time.Minute), Conclusion: "cancelled"}
			if err := f.e.SettleHostedAfterNewerReview(t.Context(), a, old, v[0], check); err == nil {
				t.Fatal("a cancelled newer check counted as a success")
			}
			check.Conclusion = "success"
			if err := f.e.SettleHostedAfterNewerReview(t.Context(), a, old, v[0], check); err != nil {
				t.Fatal(err)
			}
			err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				display, err := readAbandonedHostedActivity(ctx, tx, a.ProjectID, 2)
				if err == nil && (len(display) != 1 || display[0].EndedWithoutResultAt != at(tc.completed).Format(time.RFC3339) || display[0].CheckStopped) {
					t.Fatalf("ended display: %+v", display)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			candidates, err := f.e.PendingHostedRecoveries(t.Context(), "test-capability")
			if err != nil {
				t.Fatal(err)
			}
			for _, candidate := range candidates {
				if candidate.AttemptID == a.ID {
					t.Fatal("settled pill keeps polling the old check")
				}
			}
		})
	}
}

func TestHostedNewerExternalPublicationReleasesActiveReservationAndKeepsLateCredit(t *testing.T) {
	f, a, _ := pendingHostedSettlementFixture(t, 2)
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	registerNewerReviewProjection(f)
	response := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "active-newer-review-metadata", encoded(reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: a.Anchor.RepositoryID, Source: "synthetic-metadata", ObservedAt: stamp(), Queue: []reviews.PullInput{projectionPull(2)}}))
	if response.Code != 201 {
		t.Fatal(response.Code, response.Body.String())
	}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	oldStart := now.Add(-3 * time.Hour)
	old := ActivityEvidence{AttemptID: a.ID, HeadSHA: a.Anchor.CandidateSHA, Kind: "hosted_check_observed", ObservedAt: stamp(), TriggerID: a.ExternalID, CheckRunID: 1, CheckStartedAt: oldStart.Format(time.RFC3339)}
	if err := f.e.RecordActivityEvidence(ctx, a.ProjectID, a.ID, old); err != nil {
		t.Fatal(err)
	}
	err := f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := reviews.InitializeExternalHostedFrontier(ctx, tx, a.ProjectID, a.Anchor.RepositoryID, 2)
		if err != nil {
			return err
		}
		_, changed, err := reviews.PublishExternalHosted(ctx, tx, core.Scope{ProjectID: a.ProjectID, PrincipalID: "service-hosted-observer"}, a.Anchor.RepositoryID, 2, []reviews.RunInput{{
			SourceRunID: "run:17171717-1717-1717-1717-171717171717", HeadSHA: a.Anchor.CandidateSHA, Channel: "hosted", Reviewer: "CodeRabbit", Scope: "external hosted publication", Outcome: "completed", Attributable: true, Complete: true, StartedAt: now.Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339),
		}})
		if err == nil && !changed {
			t.Fatal("fixture publication omitted")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	publications, err := f.e.NewerHostedPublications(ctx, a, oldStart)
	if err != nil || len(publications) != 1 {
		t.Fatal(publications, err)
	}
	check := reviewprovider.HostedActivity{State: "idle", CheckStatus: "completed", SourceID: 2, StartedAt: now.Add(-time.Minute), CompletedAt: now, ObservedAt: now, Conclusion: "success"}
	if err := f.e.SettleHostedAfterNewerReview(ctx, a, old, publications[0], check); err != nil {
		t.Fatal(err)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=?`, a.ID) != 0 {
		t.Fatal("old attempt still owns a reservation")
	}
	if progress := roundRead(t, f, 2, "hosted"); progress.Used != 0 {
		t.Fatalf("inferred ending earned a round: %+v", progress)
	}
	ids, err := f.e.EndedHostedCheckIDs(ctx, a.ProjectID, SourcePlan{Repository: reviewprovider.Repository{ID: a.Anchor.RepositoryID}, Pull: reviewprovider.Pull{Number: 2, HeadSHA: a.Anchor.CandidateSHA}})
	if err != nil || len(ids) != 1 || ids[0] != old.CheckRunID {
		t.Fatal("admission did not receive the exact ended check", ids, err)
	}
	target := lifecycleTarget{project: a.ProjectID, repository: a.Anchor.RepositoryID, number: 2}
	run := reviewprovider.ExternalHostedRun{SourceID: "run:18181818-1818-1818-1818-181818181818", HeadSHA: a.Anchor.CandidateSHA, FinishedAt: now.Add(time.Second), NativeOperationID: a.OperationID, ProviderRunID: "18181818-1818-1818-1818-181818181818", TriggerCommentID: 101, Inventory: reviewprovider.HostedFindingInventory{Complete: true}}
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 1 || held {
		t.Fatal("late original result held", count, held)
	}
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 0 || held {
		t.Fatal("late original result replay duplicated or held", count, held)
	}
	if progress := roundRead(t, f, 2, "hosted"); progress.Used != 1 || progress.Dry != 1 {
		t.Fatalf("late result did not earn the original round once: %+v", progress)
	}
}

func registerNewerReviewProjection(f *attemptFixture) {
	mux := http.NewServeMux()
	f.e.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
}
