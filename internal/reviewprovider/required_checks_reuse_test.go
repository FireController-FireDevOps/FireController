package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// A production adapter shares a recent initial authority between collections
// of the same branch; green still needs its own live recheck, and an expired
// read is not reused.
func TestInitialAuthorityReuseIsRecentAndKeepsGreenRecheck(t *testing.T) {
	f, targets := cohortFixture(t, "")
	f.g.authorityReuse = initialAuthorityReuse
	protection := "/repos/owner/repo/branches/main/protection"
	o, e := f.g.ObserveCIGate(t.Context(), targets[0], "main")
	if e != nil || o.State != "satisfied" {
		t.Fatal(o.State, e)
	}
	_, first := f.snapshot()
	o, e = f.g.ObserveCIGate(t.Context(), targets[1], "main")
	if e != nil || o.State != "satisfied" {
		t.Fatal(o.State, e)
	}
	_, second := f.snapshot()
	if got := second[protection] - first[protection]; got != 1 {
		t.Fatal("second green collection should read authority once, for its recheck", got)
	}
	o.Authority.Checks[0].Context = "caller mutation"
	f.g.authorityMu.Lock()
	for key, a := range f.g.authority {
		if a.Checks[0].Context == "caller mutation" {
			t.Fatal("caller mutation reached the shared authority")
		}
		a.ObservedAt = time.Now().Add(-initialAuthorityReuse - time.Second)
		f.g.authority[key] = a
	}
	f.g.authorityMu.Unlock()
	if o, e = f.g.ObserveCIGate(t.Context(), targets[0], "main"); e != nil || o.State != "satisfied" {
		t.Fatal(o.State, e)
	}
	_, third := f.snapshot()
	if got := third[protection] - second[protection]; got != 2 {
		t.Fatal("expired authority was reused", got)
	}
}

// A cached green initial read may age well within its reuse window while the
// live branch acquires an additional requirement. A passing build never
// proves the newly required security check.
func TestInitialAuthorityReuseRejectsNewLiveRequirement(t *testing.T) {
	f := &ciObservationFixture{t: t, counts: map[string]int{}}
	const protection = "/repos/owner/repo/branches/main/protection"
	var expanded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != protection || !expanded.Load() {
			f.serve(w, r)
			return
		}
		// Retain the ordinary fixture's auth/GET checks and endpoint counter.
		recorded := httptest.NewRecorder()
		f.serve(recorded, r)
		if recorded.Code != http.StatusOK {
			t.Errorf("unexpected protection fixture status: %d", recorded.Code)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"required_status_checks": map[string]any{
			"strict": true, "contexts": []string{}, "checks": []map[string]any{
				{"context": "build", "app_id": 10},
				{"context": "security", "app_id": 10},
			},
		}})
	}))
	defer server.Close()
	f.g = testGitHub(server, "synthetic-ci-observation-token")
	f.g.authorityReuse = initialAuthorityReuse
	target := ciObservationTarget()
	first, err := f.g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || first.State != "satisfied" || !slices.Equal(first.Authority.Checks, []RequiredCheck{{Context: "build", AppID: 10}}) {
		t.Fatalf("first build-only observation: %+v %v", first, err)
	}
	_, before := f.snapshot()
	expanded.Store(true)
	second, err := f.g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || second.State != "unproven" || second.Reason != "ci_observation_changed" || second.Assessment.State != "satisfied" ||
		!slices.Equal(second.Authority.Checks, first.Authority.Checks) {
		t.Fatalf("cached initial authority did not reject the new live requirement: %+v %v", second, err)
	}
	_, after := f.snapshot()
	if after[protection]-before[protection] != 1 {
		t.Fatal("the initial authority was not reused or the final live read was skipped")
	}
	// The live bracket also replaces the shared initial authority. Once
	// reused on the next observation, security is explicitly unproven.
	third, err := f.g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || third.State != "unproven" || !slices.Equal(third.Authority.Checks, []RequiredCheck{{Context: "build", AppID: 10}, {Context: "security", AppID: 10}}) ||
		!slices.ContainsFunc(third.Assessment.Checks, func(c RequiredCIAssessmentCheck) bool { return c.Context == "security" && c.State == "unproven" }) {
		t.Fatalf("new authority did not keep missing security unproven: %+v %v", third, err)
	}
}
