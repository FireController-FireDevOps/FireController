package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestAutomaticPlanErrorReasonsAreLocalAndSanitized(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{core.Fail("overloaded", "private driver value", 503), "local_planning_overloaded"},
		{core.Fail("storage_unavailable", "private SQL", 500), "local_planning_storage_unavailable"},
		{core.Fail("forbidden", "private principal", 403), "local_planning_authorization_changed"},
		{context.DeadlineExceeded, "local_planning_deadline"}, {context.Canceled, "local_planning_cancelled"},
		{automaticProjectStateFailure("overloaded", "private invalid state", 503), "local_planning_state_invalid"},
		{errors.New("private unclassified detail"), "local_planning_failed"},
	}
	for _, c := range cases {
		if got := automaticPlanErrorReason(fmt.Errorf("wrapped: %w", c.err)); got != c.want {
			t.Fatalf("got %s want %s", got, c.want)
		}
	}
	// Source selection still uses the provider classifier, independently.
	if runReason(context.DeadlineExceeded) != "source_fetch_timeout" {
		t.Fatal("source classifier changed")
	}
}
func TestAutomaticPlanFrameMemoPreservesDependenciesAndBoundaries(t *testing.T) {
	f := nextReviewFixture(t)
	for _, lane := range []string{"hosted", "cli"} {
		nextReviewSelect(t, f, "memo-frame-"+lane, lane, &refreshTestReader{})
		err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			frame, found, err := readSourceFrame(ctx, tx, attemptProject, lane)
			if err != nil || !found {
				t.Fatalf("missing frame %v %v", found, err)
			}
			memo := context.WithValue(ctx, automaticFrameKey{}, automaticFrameSnapshot{attemptProject, lane, indexAutomaticFrame(frame), found, nil})
			for _, pull := range []int64{1, 2, 4, 999} {
				want, err := automaticDependenciesChannel(ctx, tx, attemptProject, pull, lane)
				if err != nil {
					return err
				}
				got, err := automaticDependenciesChannel(memo, tx, attemptProject, pull, lane)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s PR%d dependencies changed", lane, pull)
				}
			}
			poison := errors.New("memo error")
			poisoned := context.WithValue(ctx, automaticFrameKey{}, automaticFrameSnapshot{attemptProject, lane, nil, false, poison})
			if _, _, err := automaticDependencyIndex(poisoned, tx, attemptProject, lane); !errors.Is(err, poison) {
				t.Fatal("memo lost error")
			}
			mismatch := context.WithValue(ctx, automaticFrameKey{}, automaticFrameSnapshot{"other-project", lane, nil, false, poison})
			if _, ok, err := automaticDependencyIndex(mismatch, tx, attemptProject, lane); err != nil || !ok {
				t.Fatal("cross-project memo reused", err)
			}
			mismatch = context.WithValue(ctx, automaticFrameKey{}, automaticFrameSnapshot{attemptProject, "other-channel", nil, false, poison})
			if _, ok, err := automaticDependencyIndex(mismatch, tx, attemptProject, lane); err != nil || !ok {
				t.Fatal("cross-channel memo reused", err)
			}
			// Parent context is unchanged: memo never escapes this planning invocation.
			if ctx.Value(automaticFrameKey{}) != nil {
				t.Fatal("memo escaped parent context")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAutomaticDependencyIndexUsesOnlyRetainedParentIdentity(t *testing.T) {
	frame := sourceFrame{prefix: []framePull{
		{Number: 1, HeadSHA: "head-one"},
		{Number: 2, HeadSHA: "head-two", ParentPullNumber: 1, ParentSHA: "head-one"},
		{Number: 3, ParentPullNumber: 2, ParentSHA: "head-two"},
		{Number: 4, ParentPullNumber: 9},
	}}
	ctx := context.WithValue(t.Context(), automaticFrameKey{},
		automaticFrameSnapshot{"fixture", "hosted", indexAutomaticFrame(frame), true, nil})
	for _, tc := range []struct {
		pull int64
		want []any
	}{
		{3, []any{[]any{int64(2), "head-two", int64(1), "head-one"}, []any{int64(1), "head-one", int64(0), ""}}},
		{4, []any{[]any{int64(9), "source_prefix_incomplete"}}},
		{99, []any{}},
	} {
		got, err := automaticDependenciesChannel(ctx, nil, "fixture", tc.pull, "hosted")
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("PR%d dependencies = %v, %v; want %v", tc.pull, got, err, tc.want)
		}
	}
}

type automaticPlannerContextFixture struct {
	context.Context
	err error
}

func (c automaticPlannerContextFixture) Err() error { return c.err }

func TestAutomaticProjectReadDeadlineIsLocalOnly(t *testing.T) {
	ok := t.Context()
	deadline := automaticPlannerContextFixture{ok, context.DeadlineExceeded}
	canceled := automaticPlannerContextFixture{ok, context.Canceled}
	shared := core.Fail("overloaded", "storage busy", 503)
	for _, c := range []struct {
		name             string
		parent, snapshot context.Context
		started          bool
		readErr          error
		want             bool
	}{
		{"driver deadline may mask shared error", ok, deadline, true, context.DeadlineExceeded, false},
		{"local deadline at return", ok, deadline, true, nil, true},
		{"parent canceled", canceled, deadline, true, context.DeadlineExceeded, false},
		{"parent expired", deadline, deadline, true, context.DeadlineExceeded, false},
		{"connection not acquired", ok, deadline, false, context.DeadlineExceeded, false},
		{"shared error concurrent with deadline", ok, deadline, true, shared, false},
		{"read canceled", ok, canceled, true, context.Canceled, false},
		{"query reports deadline without local expiry", ok, ok, true, context.DeadlineExceeded, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := projectReadDeadline(c.parent, c.snapshot, c.started, c.readErr); got != c.want {
				t.Fatalf("project-local deadline = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAutomaticProjectScanContinuesOnlyAfterLocalDeadline(t *testing.T) {
	shared := core.Fail("overloaded", "storage busy", 503)
	local := &automaticProjectDeadlineError{shared}
	for _, c := range []struct {
		name        string
		first       error
		secondWorks bool
		wantVisits  []string
		wantErr     error
		wantWorked  bool
	}{
		{"later project commits", local, true, []string{"a", "b"}, nil, true},
		{"keep first deadline if nothing commits", local, false, []string{"a", "b", "c"}, local, false},
		{"do not swallow shared pressure", shared, true, []string{"a"}, shared, false},
		{"do not swallow unexpected cancellation", context.Canceled, true, []string{"a"}, context.Canceled, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var cursor string
			var visits []string
			worked, err := scanAutomaticProjects(t.Context(), []string{"a", "b", "c"}, &cursor, func(project string) (bool, error) {
				visits = append(visits, project)
				if project == "a" {
					return false, c.first
				}
				return project == "b" && c.secondWorks, nil
			})
			if worked != c.wantWorked || err != c.wantErr || !reflect.DeepEqual(visits, c.wantVisits) || cursor != c.wantVisits[len(c.wantVisits)-1] {
				t.Fatalf("worked %v error %v visits %v cursor %q", worked, err, visits, cursor)
			}
		})
	}
}
