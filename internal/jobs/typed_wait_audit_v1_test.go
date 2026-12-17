package jobs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
)

func TestTypedWaitAuditV1RetainsExactOverflowAcrossSQLiteSnapshot(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(EnsureSchema(ctx, store))
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		must(err)
	}
	const project, jobID, actor, blocker = "project_audit", "job_audit", "worker_audit", "blocker_audit"
	exec(`INSERT INTO projects VALUES(?,?,991,'synthetic/wait-audit')`, project, "Audit")
	exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,?, 'Title','Brief',NULL,'blocked',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, project, jobID)
	exec(`INSERT INTO job_typed_blockers(project_id,job_id,id,kind,detail) VALUES(?,?,?,'text','Fixture wait')`, project, jobID, blocker)
	exec(typedWaitAuditV1Schema)
	scope := core.Scope{ProjectID: project, PrincipalID: actor}
	item := job{ProjectID: project, ID: jobID, Revision: 2}
	reason := strings.Repeat("\u5b57&", 1024)
	if len(reason) != 4096 {
		t.Fatal("invalid byte-boundary setup")
	}
	clear := typedWaitClear{ID: blocker, Reason: reason}

	exec(`CREATE TRIGGER fail_wait_audit BEFORE INSERT ON job_typed_wait_audit_v1 BEGIN SELECT RAISE(ABORT,'fixture side-row failure'); END`)
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	_, err = tx.ExecContext(ctx, `DELETE FROM job_typed_blockers WHERE project_id=? AND job_id=? AND id=?`, project, jobID, blocker)
	must(err)
	if err = appendTypedWaitAuditV1(ctx, tx, scope, item, clear); err == nil {
		t.Fatal("side-record storage error must abort the clear transaction")
	}
	must(tx.Rollback())
	exec("DROP TRIGGER fail_wait_audit")
	var retained, writes int
	must(db.QueryRowContext(ctx, "SELECT count(*) FROM job_typed_blockers WHERE project_id=? AND job_id=? AND id=?", project, jobID, blocker).Scan(&retained))
	must(db.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE event_type=?", waitAuditKind).Scan(&writes))
	if retained != 1 || writes != 0 {
		t.Fatal("failure left a partial wait release or audit event", retained, writes)
	}

	tx, err = db.BeginTx(ctx, nil)
	must(err)
	defer tx.Rollback()
	if err = appendTypedWaitAuditV1(ctx, tx, scope, item, typedWaitClear{ID: blocker, Reason: reason + "x"}); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("oversized reason escaped the existing raw bound", err)
	}
	wrong := item
	wrong.ProjectID = "project_other"
	if err = appendTypedWaitAuditV1(ctx, tx, scope, wrong, clear); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("cross-project audit detail was accepted", err)
	}
	must(appendTypedWaitAuditV1(ctx, tx, scope, item, typedWaitClear{ID: blocker, Reason: "Candidate inspected."}))
	item.Revision++
	must(appendTypedWaitAuditV1(ctx, tx, scope, item, clear))
	must(tx.Commit())

	check := func(source *sql.DB) {
		t.Helper()
		must(validateTypedWaitAuditV1(ctx, source))
		var inline, overflow, gotProject, gotJob, gotActor string
		var gotRevision int64
		var gotReason []byte
		must(source.QueryRowContext(ctx, `SELECT payload_json FROM events WHERE event_type=? AND revision=2`, waitAuditKind).Scan(&inline))
		must(source.QueryRowContext(ctx, `SELECT e.project_id,e.resource_id,e.revision,e.actor_id,e.payload_json,d.reason
FROM job_typed_wait_audit_v1 d JOIN events e ON e.sequence=d.event_sequence`).Scan(&gotProject, &gotJob, &gotRevision, &gotActor, &overflow, &gotReason))
		var marker waitAuditReference
		if err := json.Unmarshal([]byte(overflow), &marker); err != nil {
			t.Fatal(err)
		}
		if inline != `{"blocker_id":"blocker_audit","reason":"Candidate inspected."}` ||
			marker != (waitAuditReference{BlockerID: blocker, ReasonStorage: "v1", ReasonSHA256: typedWaitAuditDigest([]byte(reason))}) ||
			(gotProject != project || gotJob != jobID || gotRevision != 3 || gotActor != actor) ||
			string(gotReason) != reason {
			t.Fatal("full reason, original inline audit, or exact authority binding changed")
		}
	}
	check(db)
	file := filepath.Join(t.TempDir(), "verified.sqlite")
	exec("VACUUM INTO ?", file)
	copy, err := sql.Open("sqlite", "file:"+filepath.ToSlash(file)+"?mode=ro")
	must(err)
	defer copy.Close()
	check(copy)

	exec("DELETE FROM job_typed_wait_audit_v1")
	if err = validateTypedWaitAuditV1(ctx, db); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("missing detail accepted", err)
	}
	exec(`INSERT INTO job_typed_wait_audit_v1(event_sequence,reason) SELECT sequence,? FROM events WHERE event_type=? AND revision=3`, []byte{0xff}, waitAuditKind)
	if err = validateTypedWaitAuditV1(ctx, db); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("invalid UTF-8 detail accepted", err)
	}
	exec(`UPDATE job_typed_wait_audit_v1 SET reason=?`, []byte(strings.Repeat("abcd", 1024)))
	if err = validateTypedWaitAuditV1(ctx, db); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("a different legitimate reason accepted under the event digest", err)
	}
	exec(`UPDATE job_typed_wait_audit_v1 SET reason=?`, []byte(reason))
	exec(`UPDATE events SET event_type='job.updated' WHERE event_type=? AND revision=3`, waitAuditKind)
	if err = validateTypedWaitAuditV1(ctx, db); !errors.Is(err, errTypedWaitAuditV1) {
		t.Fatal("wrong event kind accepted", err)
	}
}
