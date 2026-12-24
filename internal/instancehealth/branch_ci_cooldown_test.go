package instancehealth_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type limitedBranches struct {
	*fakeBranches
	reads int
	until time.Time
}

func (l *limitedBranches) BranchHead(context.Context, string, string) (string, error) {
	l.reads++
	return "", &reviewprovider.Error{Code: "provider_rate_limited", Status: http.StatusTooManyRequests,
		RetryTiming: reviewprovider.RetryTimingEvidence{State: "proven", NotBefore: l.until}}
}

func (l *limitedBranches) ScheduledRuns(ctx context.Context, repo string, id int64, branch string) (reviewprovider.ScheduledRunPage, error) {
	l.reads++
	return l.fakeBranches.ScheduledRuns(ctx, repo, id, branch)
}

// GitHub's secondary limit says how long to stay away. Watched branch reads
// stop at the first refusal, for every branch of that reader, until then.
func TestWatchedBranchReadsWaitOutARateLimit(t *testing.T) {
	f := setup(t)
	f.route()
	game := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"main", "develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", game); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reader := &limitedBranches{fakeBranches: &fakeBranches{}, until: now.Add(10 * time.Minute)}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	_ = m.Check(t.Context())
	if reader.reads != 1 {
		t.Fatalf("%d reads in the pass that was refused", reader.reads)
	}
	now = now.Add(5 * time.Minute)
	_ = m.Check(t.Context())
	if reader.reads != 1 {
		t.Fatalf("%d reads before the limit ended", reader.reads)
	}
	now = now.Add(6 * time.Minute)
	_ = m.Check(t.Context())
	if reader.reads != 2 {
		t.Fatalf("%d reads after the limit ended", reader.reads)
	}
}
