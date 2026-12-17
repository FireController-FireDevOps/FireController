package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSizedEnrollmentBounds(t *testing.T) {
	legacy := RoundDefaults{Hosted: RoundBounds{2, 3}, CLI: RoundBounds{2, 6}}
	for _, tc := range []struct{ files, cli, hosted int64 }{
		{-1, 6, 3}, {0, 6, 3}, {1, 1, 1}, {10, 1, 1}, {11, 2, 1}, {40, 2, 1}, {41, 3, 2}, {100, 3, 2}, {101, 6, 3},
	} {
		got := sizedEnrollmentDefaults(legacy, tc.files)
		if got.CLI != (RoundBounds{min(legacy.CLI.Minimum, tc.cli), tc.cli}) ||
			got.Hosted != (RoundBounds{min(legacy.Hosted.Minimum, tc.hosted), tc.hosted}) {
			t.Fatalf("size %d: %+v", tc.files, got)
		}
	}
}

func TestSizedEnrollmentPersistsKnownSizeOnlyAndExplicitGrantWins(t *testing.T) {
	f := newAttemptFixture(t)
	for _, ensure := range []func(context.Context, *core.Store) error{reviews.EnsureSchema, EnsureEvidenceSchema, EnsureAdjudicationSchema} {
		if err := ensure(t.Context(), f.store); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	f.e, err = New(f.store, attemptCapabilities, WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	reviews.Register(mux, f.store)
	f.handler = mux
	scope := f.scope(t, attemptProject, f.admin, true)
	var calls = []struct{ number, files int64 }{{2, 2}, {4, 20}, {6, 42}, {8, 0}, {10, 102}, {12, 2}}
	pulls := make([]reviews.PullInput, 0, len(calls))
	for _, tc := range calls {
		p := projectionPull(tc.number)
		if tc.number != 8 {
			p.Diff = &reviews.PullDiff{Files: tc.files}
		}
		pulls = append(pulls, p)
	}
	observed := reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "exact-sizing-fixture", ObservedAt: "2026-01-01T00:00:00Z", Queue: pulls}
	w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "size-seen", encoded(observed))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := f.e.Configure(t.Context(), scope, "initial", enrollmentConfiguration(0, []int64{2, 4}, []string{"cli", "hosted"})); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 2, "cli"); got.Minimum != 1 || got.Maximum != 1 {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 4, "cli"); got.Minimum != 2 || got.Maximum != 2 {
		t.Fatal(got)
	}
	// A base-only source change leaves the existing display diff but must
	// never reuse its old exact enrollment count.
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		var pins map[int64]reviews.SourceMetadataPin
		pins, err = reviews.PinSourceMetadata(ctx, tx, attemptProject, []int64{12})
		if err != nil {
			return err
		}
		moved := projectionPull(12)
		moved.BaseSHA = strings.Repeat("c", 40)
		moved.Complete, moved.CIState, moved.Mergeability = false, "", ""
		_, e := reviews.PublishSourceMetadata(ctx, tx, scope, 801, pins, []reviews.PullInput{moved})
		return e
	}); err != nil {
		t.Fatal(err)
	}
	// #2 and #4 are already configured; change no existing control.
	old := roundRead(t, f, 2, "cli")
	key := "sized-enroll"
	maxCLI := int64(9)
	input := QueueChange{PullNumber: 6, ExpectedConfigurationRevision: 1, Rounds: map[string]QueueAddRound{"cli": {Maximum: &maxCLI}}}
	if _, err := f.e.ChangeQueue(t.Context(), scope, key, "add", input); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 6, "hosted"); got.Maximum != 2 || got.Minimum != 2 || got.Taper != roundTaper("hosted") {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 6, "cli"); got.Maximum != 9 || got.Minimum != 0 || got.Taper != roundTaper("cli") {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 2, "cli"); !reflect.DeepEqual(got, old) {
		t.Fatal("existing changed", got, old)
	}
	for _, n := range []int64{8, 10, 12} {
		rev := n/2 - 2
		if _, err := f.e.ChangeQueue(t.Context(), scope, fmt.Sprintf("fallback-%d", n), "add", QueueChange{PullNumber: n, ExpectedConfigurationRevision: rev}); err != nil {
			t.Fatal(err)
		}
		if got := roundRead(t, f, n, "cli"); got.Maximum != 6 || got.Minimum != 2 {
			t.Fatal(got)
		}
	}
	if _, err := f.e.ChangeQueue(t.Context(), scope, key, "add", input); err != nil {
		t.Fatal("replay failed", err)
	}
}
