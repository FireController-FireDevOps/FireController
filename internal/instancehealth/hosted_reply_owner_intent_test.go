package instancehealth_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestExpiredHostedReplyWaitRecordsCurrentReviewOwnerNotice(t *testing.T) {
	for outcome, phrase := range map[string]string{"no_reply": "through the reply wait and its one re-ask", reviewexec.HostedReplySourceReadFailed: "abandon_reply_wait"} {
		t.Run(outcome, func(t *testing.T) {
			checkExpiredReplyOwnerNotice(t, outcome, phrase)
		})
	}
}

func checkExpiredReplyOwnerNotice(t *testing.T, outcome, phrase string) {
	t.Helper()
	f := setup(t)
	f.route()
	owner := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Review owner"})
	requester := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Requester"})
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	scope := core.Scope{ProjectID: f.other, PrincipalID: "service-lifecycle-sync"}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	at := now.Format(time.RFC3339Nano)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		var repo int64
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, f.other).Scan(&repo); err != nil {
			return err
		}
		if err := seedExecutionConfig(ctx, tx, f.other, 7); err != nil {
			return err
		}
		if _, err := reviews.PublishExecutionQueue(ctx, tx, scope, nil, []int64{7}, 0); err != nil {
			return err
		}
		if err := reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: f.other, WorkerID: owner}, 7); err != nil {
			return err
		}
		pins, err := reviews.PinSourceMetadata(ctx, tx, f.other, []int64{7})
		if err != nil {
			return err
		}
		if _, err := reviews.PublishSourceStatus(ctx, tx, scope, repo, pins, []reviews.SourceStatus{
			{Pull: reviews.PullInput{Number: 7, Title: "Waiting for Hosted", State: "open", HeadSHA: head, BaseSHA: base, BaseRef: "main"}, CIState: "success"},
		}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_operations
			(id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
			VALUES ('op-unanswered',?,'',?,1,7,'hosted',?,'held',1,?,'',?,?,'',1)`, f.other, requester, head, reviewexec.HostedReplyWaitReason, at, at); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO review_hosted_reply_waits
			(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,outcome,updated_at)
			VALUES ('op-unanswered',?,'',7,?,'',1,'expired',3,?,?,?,?)`, f.other, head, at, at, outcome, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// No pusher is installed. Inspect only notice rows in the disposable database.
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var all, owned int
	if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(sum(recipient_worker_id=?),0)
		FROM inbox_messages WHERE project_id=? AND instr(body,'PR #7 at aaaaaaaaaaaa')>0
		AND instr(body,?)>0`, owner, f.other, phrase).Scan(&all, &owned); err != nil {
		t.Fatal(err)
	}
	if all != 1 || owned != 1 {
		t.Fatalf("Hosted wait notice count=%d owner notices=%d; want exactly one owner notice", all, owned)
	}
}
