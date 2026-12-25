package backup

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestReviewOnlyIdentityBackupRestorePreservesSelectionAndEvidence(t *testing.T) {
	f := historyInventoryAPIFixture(t)
	input := reviews.SubagentRecordRequest{PullNumber: 99, HeadSHA: strings.Repeat("a", 40), Reviewer: "Independent worker", Scope: "Maintenance", StartedAt: "2026-01-01T01:00:00Z", FinishedAt: "2026-01-01T01:01:00Z", Findings: []reviews.SubagentFindingInput{}, Finalized: true}
	receipt := f.request(t, http.MethodPost, "/api/v1/projects/"+f.project+"/reviews/subagent-reports", input)
	if id, ok := receipt["id"].(string); !ok || id == "" {
		t.Fatal("no receipt")
	}
	before := backupRows(t, f.store.DB())
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	if _, err := Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal(err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	after := backupRows(t, db)
	for _, table := range []string{"review_pull_versions", "review_run_versions", "review_pull_memberships", "review_run_memberships", "review_current_pulls", "review_workspace", "review_snapshots"} {
		if before[table] != after[table] {
			t.Fatal("restore changed retained evidence", table)
		}
	}
	var storedSelection int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('review_pull_versions') WHERE name='delivery_selected'`).Scan(&storedSelection); err != nil || storedSelection != 0 {
		t.Fatalf("stored Delivery selection columns=%d, err=%v", storedSelection, err)
	}
	var selected int
	if err := db.QueryRow(`SELECT delivery_selected FROM review_workspace w JOIN review_pulls p USING(project_id,snapshot_id) WHERE w.project_id=? AND p.number=99`, f.project).Scan(&selected); err != nil || selected != 0 {
		t.Fatal("restored review was enrolled", selected, err)
	}
	if _, err := f.store.DB().Exec(`DELETE FROM review_queue_snapshots WHERE project_id=?`, f.project); err != nil {
		t.Fatal(err)
	}
	_, err = Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "refused"))
	backupCode(t, err, "backup_invalid")
}

// Keep this happy path independent of the missing-link refusal case above.
func TestDeliveryQueueAuthorityBackupRestorePreservesHistoricalSelection(t *testing.T) {
	f := historyInventoryAPIFixture(t)
	makePull := func(number int64, title string) reviews.PullInput {
		return reviews.PullInput{Number: number, Title: title, State: "open", HeadSHA: strings.Repeat("a", 40),
			BaseRef: "main", BaseSHA: strings.Repeat("b", 40), CIState: "pending", Mergeability: "unknown", Complete: true}
	}
	first, second := makePull(17, "First pull"), makePull(4, "Second pull")
	zero, one, two := int64(0), int64(1), int64(2)
	req := reviews.ObservationRequest{ExpectedRevision: &zero, RepositoryID: 991, Source: "queue-order-backup-proof",
		ObservedAt: "2026-01-01T00:00:00Z", Queue: []reviews.PullInput{first, second}}
	path := "/api/v1/projects/" + f.project + "/reviews/observations"
	f.request(t, http.MethodPost, path, req)
	req.ExpectedRevision, req.ObservedAt = &one, "2026-01-01T00:01:00Z"
	req.Queue = []reviews.PullInput{second, first}
	f.request(t, http.MethodPost, path, req)
	req.ExpectedRevision, req.ObservedAt = &two, "2026-01-01T00:02:00Z"
	req.Queue = []reviews.PullInput{second}
	req.Retired = []reviews.RetiredPull{{Number: 17, Reason: "superseded"}}
	f.request(t, http.MethodPost, path, req)

	const orders = `SELECT v.queue_json FROM review_snapshots s
 JOIN review_queue_snapshots q USING(project_id,snapshot_id)
 JOIN review_queue_versions v ON (v.project_id,v.id)=(q.project_id,q.queue_version)
 WHERE s.project_id=? AND s.revision IN (1,2,3) ORDER BY s.revision`
	assertOrders := func(db *sql.DB) {
		t.Helper()
		rows, err := db.QueryContext(t.Context(), orders, f.project)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var order string
			if err := rows.Scan(&order); err != nil {
				t.Fatal(err)
			}
			got = append(got, order)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 || got[0] != "[17,4]" || got[1] != "[4,17]" || got[2] != "[4]" {
			t.Fatalf("unexpected authoritative Delivery queues: %v", got)
		}
	}
	assertOrders(f.store.DB())
	if err := ValidateSource(t.Context(), f.dir); err != nil {
		t.Fatal("linked source did not pass read-only backup preflight", err)
	}
	before := backupRows(t, f.store.DB())
	bundle := restoreBundle(t, f)
	destination := filepath.Join(t.TempDir(), "inactive")
	if _, err := Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal(err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertOrders(db)
	for _, tc := range []struct {
		revision, number int
		selected         bool
	}{{2, 17, true}, {2, 4, true}, {3, 17, false}, {3, 4, true}} {
		var selected bool
		err := db.QueryRowContext(t.Context(), `SELECT EXISTS(
			SELECT 1 FROM review_snapshots s JOIN review_pulls p USING(project_id,snapshot_id)
			WHERE s.project_id=? AND s.revision=? AND p.number=? AND p.delivery_selected=1)`, f.project, tc.revision, tc.number).Scan(&selected)
		if err != nil || selected != tc.selected {
			t.Fatalf("restored revision %d pull %d selected=%t, want %t, err=%v", tc.revision, tc.number, selected, tc.selected, err)
		}
	}
	after := backupRows(t, db)
	for _, table := range []string{"review_queue_snapshots", "review_queue_versions"} {
		if before[table] == "" || before[table] != after[table] {
			t.Fatal("restore changed retained queue authority", table)
		}
	}
}
