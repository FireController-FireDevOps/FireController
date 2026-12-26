package instancehealth

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBranchNoticeHeldPagesDoNotStarveOrdinaryQueue(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	at := stamp(now)
	write := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	write(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES
  ('unknown','Unknown',1,'example/unknown'),('valid','Valid',2,'example/valid'),('archived','Archived',3,'example/archived')`)
	write(`INSERT INTO project_watched_branches(project_id,branches_json,revision,actor_id,updated_at) VALUES
  ('unknown','malformed',1,'fixture',?),('valid','["main"]',1,'fixture',?),('archived','["main"]',1,'fixture',?)`, at, at, at)
	write(`INSERT INTO project_archives(project_id,archived_at,actor_id) VALUES('archived',?,'fixture')`, at)
	seed := func(id, kind, subject, state, resolved, pushed string) {
		t.Helper()
		write(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
  resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
  VALUES(?,?,?,'critical',?,?,?,1,'fixture',?,'','',0,'',?,'')`, id, kind, subject, state, at, at, resolved, pushed)
	}
	for i := 0; i < 40; i++ {
		seed(fmt.Sprintf("a%02d", i), branchCIKind, fmt.Sprintf("unknown branch-%02d", i), "open", "", "")
	}
	seed("a40", branchCIKind, "valid no-longer-watched", "open", "", "")
	seed("a41", branchCIKind, "archived main", "open", "", "")
	seed("a42", branchCIKind, "legacy-ambiguous", "open", "", "")
	seed("n1", "disk_low", "ordinary", "open", "", "")
	seed("n2", branchCIKind, "valid main", "open", "", "")
	seed("z1", branchCIKind, "project old-first", "resolved", stamp(now.Add(-2*time.Minute)), at)
	seed("z2", branchCIKind, "project old-second", "resolved", stamp(now.Add(-time.Minute)), at)
	calls := make(chan string, 60)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, part, _ := strings.Cut(string(b), " Issue ")
		id, _, _ := strings.Cut(part, ".")
		if stem, _, found := strings.Cut(id, " opened"); found {
			id = stem
		}
		calls <- id
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher(receiver.URL, receiver.Client())})
	sweep := func(want []string) {
		t.Helper()
		err := m.push(ctx, now)
		if err != nil && !strings.Contains(err.Error(), "Stored watched branches are unavailable.") {
			t.Fatal(err)
		}
		var got []string
		for len(calls) > 0 {
			got = append(got, <-calls)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got sends %q, want %q", got, want)
		}
	}
	sweep([]string{"z1"})
	sweep([]string{"z2"})
	sweep([]string{"n1", "n2"})
	var held, stamped int
	if err := store.DB().QueryRow(`SELECT count(*),coalesce(sum(last_push_at<>'' OR clear_pushed_at<>''),0)
 FROM instance_health_issues WHERE id LIKE 'a%'`).Scan(&held, &stamped); err != nil || held != 43 || stamped != 0 {
		t.Fatalf("held=%d stamped=%d err=%v", held, stamped, err)
	}
	write(`UPDATE project_watched_branches SET branches_json='["branch-00"]' WHERE project_id='unknown'`)
	sweep([]string{"a00"})
}
