package instancehealth

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A recurring fault class is named before a deploy shortly before the
// report is blamed; a deploy is blamed only for a first case.
func TestLikelyCauseNamesARecurringClassBeforeADeploy(t *testing.T) {
	first := time.Date(2026, 12, 11, 11, 20, 0, 0, time.UTC)
	deploy := []string{"started 2026-12-11 11:05Z, source abc"}
	op := &triageOperation{state: "failed", reason: "hosted_finished_incomplete"}
	recurring := &Triage{FaultClass: "hosted_finished_incomplete", Deploys: deploy, EarlierThisWeek: []string{"#135", "#137"}}
	if got := likelyCause(recurring, op, first, first); !strings.HasPrefix(got, "Recurring parser gap") || !strings.Contains(got, "2 more time(s)") {
		t.Fatal("recurring unread review blamed elsewhere:", got)
	}
	other := &Triage{FaultClass: "import_wrong", Deploys: deploy, EarlierThisWeek: []string{"x"}}
	if got := likelyCause(other, nil, first, first); !strings.HasPrefix(got, "Recurring controller fault") {
		t.Fatal("recurring class blamed on the deploy:", got)
	}
	fresh := &Triage{FaultClass: "import_wrong", Deploys: deploy}
	if got := likelyCause(fresh, nil, first, first); !strings.Contains(got, "deploy or restart at") {
		t.Fatal("first case right after a deploy:", got)
	}
}

func TestTriageOnlyCountsRestartsBeforeReport(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first := time.Date(2026, 12, 15, 18, 0, 10, 0, time.UTC)
	if _, err := store.DB().Exec("INSERT INTO instance_boots VALUES('after','fixture',?,0,'')", stamp(first.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	triage, err := buildTriage(ctx, tx, Issue{Kind: "controller_fault", FirstSeenAt: stamp(first)}, first.Add(time.Hour))
	if err != nil || len(triage.Deploys) != 0 || !strings.HasPrefix(triage.LikelyCause, "Unknown") {
		t.Fatal(triage, err)
	}
}
