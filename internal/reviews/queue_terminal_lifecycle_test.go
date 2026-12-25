package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestActiveReviewWindowCapsFinishedAndRestoresReopen(t *testing.T) {
	f := newAPIFixture(t)
	at := time.Now().UTC().Truncate(time.Second)
	pulls := []PullInput{samplePull(1, "open"), samplePull(2, "open")}
	pulls[0].State, pulls[1].State = "open", "open"
	for i := int64(3); i <= 14; i++ {
		p := samplePull(i, "merged")
		p.MergedAt = at.Add(time.Duration(3-i) * time.Minute).Format(time.RFC3339Nano)
		pulls = append(pulls, p)
	}
	unknownClose := samplePull(15, "closed")
	unknownClose.State = "closed"
	pulls = append(pulls, unknownClose)
	f.observe(t, reviewRequest(0, pulls), "queue-terminal-seed")
	pin := sourcePins(t, f, 1)
	closeAt := at.Add(time.Minute).Format(time.RFC3339Nano)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		p := pulls[0]
		p.State, p.Complete, p.CIState, p.Mergeability, p.MergeStateStatus = "closed", false, "", "", ""
		_, err := PublishVerifiedSourceStatus(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: "service-lifecycle-sync"}, 701, pin, SourceStatus{
			Pull: p, VerifiedRepository: reviewprovider.Repository{ID: 701, FullName: "owner/repository"},
		}, closeAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	get := func(view, token string) QueueResponse {
		t.Helper()
		query := url.Values{"view": {view}, "limit": {"7"}}
		if token != "" {
			query.Set("cursor", token)
		}
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+f.project+"/reviews/queue?"+query.Encode(), nil)
		r.Header.Set("Authorization", "Bearer "+f.readToken)
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		var page QueueResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("invalid queue page: %d %s", w.Code, w.Body.String())
		}
		return page
	}
	first := get("active", "")
	if first.HeadPosition == nil || *first.HeadPosition != 10 || len(first.Items) != 7 ||
		first.Items[0].Number != 1 || first.Items[0].ClosedAt != closeAt || !first.HasMore {
		t.Fatalf("first active page: %+v", first)
	}
	second := get("active", first.Cursor)
	if second.SnapshotID != first.SnapshotID || len(second.Items) != 4 || second.HasMore ||
		second.Items[3].Number != 2 || second.Items[3].State != "open" {
		t.Fatalf("second active page: %+v", second)
	}
	finished := get("finished", "")
	if len(finished.Items) != 7 || finished.Items[0].Number != 1 || finished.Items[0].ClosedAt != closeAt {
		t.Fatalf("finished history: %+v", finished)
	}
	merged := get("merged", "")
	if len(merged.Items) != 7 || merged.Items[0].State != "merged" || merged.Items[0].ClosedAt != "" {
		t.Fatalf("legacy merged-only history: %+v", merged)
	}
	publishTopologyFacts(t, f, pulls[0])
	renamed := pulls[1]
	renamed.Title += " (updated)"
	publishTopologyFacts(t, f, renamed)
	reopened := get("active", "")
	if reopened.HeadPosition == nil || *reopened.HeadPosition != 10 {
		t.Fatalf("reopened position: %+v", reopened)
	}
	reopenedPage := get("active", reopened.Cursor)
	if len(reopenedPage.Items) != 5 || reopenedPage.Items[3].Number != 1 || reopenedPage.Items[3].ClosedAt != "" ||
		reopenedPage.Items[4].Number != 2 || reopenedPage.Items[4].Title != renamed.Title {
		t.Fatalf("reopened configured slot: %+v", reopenedPage)
	}
	// A continuation issued before reopening keeps its original facts.
	pinned := get("active", first.Cursor)
	if pinned.SnapshotID != first.SnapshotID || len(pinned.Items) != len(second.Items) ||
		pinned.Items[3].Number != 2 || pinned.Items[3].Title != pulls[1].Title {
		t.Fatalf("old snapshot continuation moved: %+v", pinned)
	}
}
