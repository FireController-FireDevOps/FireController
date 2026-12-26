package reviewexec

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const (
	enrollBot   = int64(29139614)
	enrollHuman = int64(5009589)
	enrollHead  = "1111111111111111111111111111111111111111"
	enrollHead2 = "2222222222222222222222222222222222222222"
)

type enrollSource struct {
	pulls []reviewprovider.MergeGatePull
}

func (s *enrollSource) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	return reviewprovider.Repository{ID: 1, FullName: "owner/repo", DefaultBranch: "main"}, nil
}

func (s *enrollSource) OpenMergeGatePulls(context.Context, reviewprovider.Repository) ([]reviewprovider.MergeGatePull, error) {
	return s.pulls, nil
}

func autoEnrollFixture(t *testing.T) *attemptFixture {
	t.Helper()
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4)
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject)
	return f
}

// A push leaves the lanes closed. A manual grant makes the PR waiting work again.
func TestAutoEnrollAddsChecksAndReviewsForeignCommits(t *testing.T) {
	f := autoEnrollFixture(t)
	scope := selectionScope(t, f, attemptProject, f.writer, "write")
	rules := `[{"author_id":29139614,"login":"deps-bot[bot]","rounds":{"cli":{"closed":true},"hosted":{"closed":true}}}]`
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := f.e.writeAutoEnrollSetting(ctx, tx, scope, "", &rules, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	source := &enrollSource{pulls: []reviewprovider.MergeGatePull{
		{Number: 7, AuthorID: enrollBot, HeadSHA: enrollHead},
		{Number: 8, AuthorID: enrollHuman, HeadSHA: enrollHead},
		{Number: 9, AuthorID: enrollBot, HeadSHA: enrollHead},
	}}
	sources := func(string) AutoEnrollSource { return source }
	pass := func() {
		t.Helper()
		if err := f.e.AutoEnrollPass(t.Context(), attemptProject, sources); err != nil {
			t.Fatal(err)
		}
	}
	// #9 was removed by hand before: it must stay out.
	queueChangeHTTP(t, f, f.writer, "hand-add-9", "add", QueueChange{ExpectedConfigurationRevision: 1, PullNumber: 9})
	queueChangeHTTP(t, f, f.writer, "hand-remove-9", "remove", QueueChange{ExpectedConfigurationRevision: 2, PullNumber: 9, Reason: "superseded"})
	pass()
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(project.Configuration.Queue, []int64{2, 4, 7}) {
		t.Fatalf("queue %v", project.Configuration.Queue)
	}
	for _, channel := range []string{"cli", "hosted"} {
		if c := roundRead(t, f, 7, channel); !c.Closed {
			t.Fatalf("%s lane open: %+v", channel, c)
		}
	}
	unreviewed := func(number int64) bool {
		t.Helper()
		var got bool
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			got, err = AutoEnrolledUnreviewed(ctx, tx, attemptProject, number)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !unreviewed(7) || unreviewed(2) {
		t.Fatal("only the auto-added PR with closed lanes is out of the work waits")
	}
	pass()
	for _, channel := range []string{"cli", "hosted"} {
		roundGrant(t, f, 7, channel, roundRead(t, f, 7, channel).Revision, 0, 2, "manual-grant-"+channel)
	}
	if unreviewed(7) {
		t.Fatal("a PR under review must count as waiting work again")
	}
	if got, err := f.e.MergeGateReviewReasons(t.Context(), project, 7); err != nil || !slices.Contains(got, "review_rounds_pending") {
		t.Fatalf("reviewed PR reasons %v, %v", got, err)
	}
}

// A lost authorizer stops adding, shows on the setting and is announced once.
func TestAutoEnrollStopsVisiblyWhenAuthorizerLosesAccess(t *testing.T) {
	f := autoEnrollFixture(t)
	scope := selectionScope(t, f, attemptProject, f.writer, "write")
	rules := `[{"author_id":29139614,"rounds":{"cli":{"closed":true}}}]`
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := f.e.writeAutoEnrollSetting(ctx, tx, scope, "", &rules, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	admissionSQL(t, f, `UPDATE credentials SET revoked=1 WHERE id=(SELECT credential_id FROM review_auto_enroll WHERE project_id=?)`, attemptProject)
	source := &enrollSource{pulls: []reviewprovider.MergeGatePull{{Number: 7, AuthorID: enrollBot, HeadSHA: enrollHead}}}
	for range 2 {
		if err := f.e.AutoEnrollPass(t.Context(), attemptProject, func(string) AutoEnrollSource { return source }); err != nil {
			t.Fatal(err)
		}
	}
	var notice string
	var noticed int64
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if notice, err = f.e.autoEnrollNotice(ctx, tx, attemptProject, ""); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT notice_revision FROM review_auto_enroll WHERE project_id=?`, attemptProject).Scan(&noticed)
	}); err != nil {
		t.Fatal(err)
	}
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil || slices.Contains(project.Configuration.Queue, 7) || !strings.HasPrefix(notice, "Stopped") || noticed != 1 {
		t.Fatalf("queue %v notice %q noticed %d: %v", project.Configuration.Queue, notice, noticed, err)
	}
}

// With nobody in the coordinator role, the stopped alert goes to operations
// instead of disappearing; with a coordinator, only the coordinator hears.
func TestAutoEnrollStoppedAlertReachesOperationsWithoutCoordinator(t *testing.T) {
	for _, withCoordinator := range []bool{false, true} {
		f := autoEnrollFixture(t)
		scope := selectionScope(t, f, attemptProject, f.writer, "write")
		rules := `[{"author_id":29139614,"rounds":{"cli":{"closed":true}}}]`
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := f.e.writeAutoEnrollSetting(ctx, tx, scope, "", &rules, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'ops-worker','Operator')`, attemptProject)
		admissionSQL(t, f, `INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,'test','2026-12-22T00:00:00Z')`, attemptProject)
		admissionSQL(t, f, `INSERT INTO instance_operators(project_id,worker_id) VALUES(?,'ops-worker')`, attemptProject)
		if withCoordinator {
			admissionSQL(t, f, `INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator','selection-worker',1,'test','2026-12-22T00:00:00Z')`, attemptProject)
		}
		admissionSQL(t, f, `UPDATE credentials SET revoked=1 WHERE id=(SELECT credential_id FROM review_auto_enroll WHERE project_id=?)`, attemptProject)
		source := &enrollSource{}
		for range 2 {
			if err := f.e.AutoEnrollPass(t.Context(), attemptProject, func(string) AutoEnrollSource { return source }); err != nil {
				t.Fatal(err)
			}
		}
		var operator, coordinator int
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			count := `SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND origin_kind='controller' AND body LIKE '%Automatic queueing%stopped%'`
			if err := tx.QueryRowContext(ctx, count, "ops-worker").Scan(&operator); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, count, "selection-worker").Scan(&coordinator)
		}); err != nil {
			t.Fatal(err)
		}
		if withCoordinator && (coordinator != 1 || operator != 0) || !withCoordinator && (operator != 1 || coordinator != 0) {
			t.Fatalf("with coordinator %v: operator told %d times, coordinator %d", withCoordinator, operator, coordinator)
		}
	}
}

func enrolledClosedPR(t *testing.T) (*attemptFixture, *enrollSource, func() error) {
	t.Helper()
	f := autoEnrollFixture(t)
	scope := selectionScope(t, f, attemptProject, f.writer, "write")
	rules := `[{"author_id":29139614,"rounds":{"cli":{"closed":true},"hosted":{"closed":true}}}]`
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := f.e.writeAutoEnrollSetting(ctx, tx, scope, "", &rules, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	source := &enrollSource{pulls: []reviewprovider.MergeGatePull{{Number: 7, AuthorID: enrollBot, HeadSHA: enrollHead}}}
	pass := func() error {
		return f.e.AutoEnrollPass(t.Context(), attemptProject, func(string) AutoEnrollSource { return source })
	}
	if err := pass(); err != nil {
		t.Fatal(err)
	}
	return f, source, pass
}

func TestAutoEnrollKeepsReviewsClosedAcrossPushes(t *testing.T) {
	f, source, pass := enrolledClosedPR(t)
	source.pulls[0].HeadSHA = enrollHead2
	if err := pass(); err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{"cli", "hosted"} {
		if !roundRead(t, f, 7, channel).Closed {
			t.Errorf("%s reopened on push", channel)
		}
	}
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	if reasons, err := f.e.MergeGateReviewReasons(t.Context(), project, 7); err != nil || len(reasons) != 0 {
		t.Fatalf("closed PR held after push: %v, %v", reasons, err)
	}
}

func TestAutoEnrollLongHistoryKeepsClosedPR(t *testing.T) {
	f, _, _ := enrolledClosedPR(t)
	// Older receipts sort before the live PR in both storage and primary key order.
	admissionSQL(t, f, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<10000)
 INSERT INTO receipts(rowid,instance_id,principal_id,project_id,operation,target,key,fingerprint,response_json)
 SELECT -i,'aaa','aaa',?,'reviews.queue.add','configuration','auto-enroll:'||(100+i)||':2','test','{}' FROM n`, attemptProject)
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		closed, err := AutoEnrolledUnreviewed(ctx, tx, attemptProject, 7)
		if err == nil && !closed {
			t.Error("history hid the closed PR")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func replaceEnrollmentRules(t *testing.T, f *attemptFixture, rev int64, rules string) {
	t.Helper()
	scope := selectionScope(t, f, attemptProject, f.writer, "write")
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := f.e.writeAutoEnrollSetting(ctx, tx, scope, "", &rules, rev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAutoEnrollRulesClearedDuringRead(t *testing.T) {
	f := autoEnrollFixture(t)
	replaceEnrollmentRules(t, f, 0, `[{"author_id":29139614,"rounds":{"cli":{"closed":true}}}]`)
	err := f.e.AutoEnrollPass(t.Context(), attemptProject, func(string) AutoEnrollSource {
		replaceEnrollmentRules(t, f, 1, "")
		return &enrollSource{pulls: []reviewprovider.MergeGatePull{{Number: 7, AuthorID: enrollBot, HeadSHA: enrollHead}}}
	})
	if got := storedConfigurationQueue(t, f.store.DB(), attemptProject); err == nil || !slices.Equal(got, []int64{2, 4}) {
		t.Fatalf("stale rule added a PR: %v, %v", got, err)
	}
}
