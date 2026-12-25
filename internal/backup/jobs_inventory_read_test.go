package backup

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestJobsInventoryOperationalReadFailureIsUnavailable(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// A completed transaction can no longer perform a read even while the
	// caller's context is healthy. This is not evidence of invalid data.
	if err := validateJobSummaryRows(ctx, tx); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("summary read lost operational error: %v", err)
	}
	requireCode := func(err error, want string) {
		t.Helper()
		var typed *core.Error
		if !errors.As(err, &typed) || typed.Code != want {
			t.Fatalf("error %v want %s", err, want)
		}
	}
	requireCode(validateJobsOwnedRows(ctx, tx, map[string]int{"jobs": jobs.SchemaVersion, jobs.ProgressRetentionDomain: 1, jobs.AssignmentProvenanceDomain: 1, jobs.JobChangesDomain: 1}), "backup_unavailable")
	requireCode(validateJobsOwnedSchema(ctx, tx, map[string]int{"jobs": jobs.SchemaVersion, jobs.ProgressRetentionDomain: 1, jobs.AssignmentProvenanceDomain: 1, jobs.JobChangesDomain: 1}), "backup_unavailable")
	requireCode(validatedSchemaInventoryError(ctx, jobs.ValidateCurrentJobsSchema(ctx, tx)), "backup_unavailable")
	requireCode(validateJobAssignmentPhysicalSchema(ctx, tx), "backup_unavailable")
	layoutErr := jobs.ValidateAssignmentProvenanceLayoutForBackup(ctx, tx)
	if !errors.Is(layoutErr, sql.ErrTxDone) {
		t.Fatalf("assignment layout read lost operational error: %v", layoutErr)
	}
	requireCode(jobsInventoryReadError(ctx, layoutErr), "backup_unavailable")
	requireCode(validateUnifiedJobProgressPhysicalSchema(ctx, tx, true), "backup_unavailable")
	requireCode(validateJobsWorkerStatusIndex(ctx, tx, 10), "backup_unavailable")
	requireCode(jobsInventoryReadError(ctx, invalid()), "backup_invalid")
	requireCode(jobsInventoryReadError(ctx, core.Fail("storage_unavailable", "invalid retained job", 500)), "backup_invalid")
}

func TestJobAssignmentPhysicalSchemaDistinguishesInvalidFromUnavailable(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if err := validateJobAssignmentPhysicalSchema(ctx, f.store.DB()); err != nil {
		t.Fatalf("canonical assignment schema: %v", err)
	}
	if _, err := f.store.DB().ExecContext(ctx, "DROP TRIGGER job_assignment_cutover_update"); err != nil {
		t.Fatal(err)
	}
	requireCode := func(ctx context.Context, want string, status int) {
		t.Helper()
		err := validateJobAssignmentPhysicalSchema(ctx, f.store.DB())
		var typed *core.Error
		if !errors.As(err, &typed) || typed.Code != want || typed.Status != status {
			t.Fatalf("assignment validation got %v, want %s (%d)", err, want, status)
		}
	}
	requireCode(ctx, "backup_invalid", 400)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	requireCode(cancelled, "backup_unavailable", 503)
}

func TestJobsSchemaInventoryAcceptsCleanAbsentAndCurrentJobs(t *testing.T) {
	ctx := t.Context()
	s, err := core.Open(ctx, filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := validateJobsOwnedSchema(ctx, s.DB(), map[string]int{}); err != nil {
		t.Fatal("clean absent Jobs domain", err)
	}
	if err := jobs.EnsureSchema(ctx, s); err != nil {
		t.Fatal("install current Jobs domain", err)
	}
	if err := validateJobsOwnedSchema(ctx, s.DB(), map[string]int{
		"jobs":                          jobs.SchemaVersion,
		jobs.ProgressRetentionDomain:    1,
		jobs.AssignmentProvenanceDomain: 1,
		jobs.JobChangesDomain:           1,
		jobs.TypedWaitAuditDomain:       jobs.TypedWaitAuditSchemaVersion,
	}); err != nil {
		t.Fatal("current Jobs domain", err)
	}
}

func TestAbsentJobsReservesAssignmentProvenanceNamesAcrossKinds(t *testing.T) {
	ctx := t.Context()
	s, err := core.Open(ctx, filepath.Join(t.TempDir(), "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := validateJobsOwnedSchema(ctx, s.DB(), map[string]int{}); err != nil {
		t.Fatal("clean absent Jobs domain", err)
	}
	if _, err := s.DB().ExecContext(ctx, "CREATE INDEX JOB_ASSIGNMENT_PROVENANCE_EVENT ON projects(id)"); err != nil {
		t.Fatal(err)
	}
	backupCode(t, validateJobsOwnedSchema(ctx, s.DB(), map[string]int{}), "backup_invalid")
}
