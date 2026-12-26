package reviewprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestInitialAuthorityReuseCannotMaskCanceledCapacityObservation(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/repos/owner/repo/branches/main/protection":
			checks := make([]map[string]any, 129)
			for i := range checks {
				checks[i] = map[string]any{"context": fmt.Sprintf("check-%03d", i), "app_id": 10}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"required_status_checks": map[string]any{"strict": true, "contexts": []string{}, "checks": checks}})
		case "/repos/owner/repo/rules/branches/main":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected provider request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := testGitHub(server, "token")
	g.authorityReuse = initialAuthorityReuse
	authority, err := g.RequiredCheckAuthority(t.Context(), "owner/repo", "main")
	if err != nil || authority.State != "complete" || len(authority.Checks) != 129 || calls.Load() != 2 {
		t.Fatalf("failed to warm exact authority: %+v %v calls=%d", authority, err, calls.Load())
	}
	target := ciObservationTarget()
	out, err := g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || out.Reason != "ci_required_context_capacity" || out.State != "unproven" || calls.Load() != 2 {
		t.Fatalf("live cached capacity result: %+v %v calls=%d", out, err, calls.Load())
	}
	for _, mode := range []string{"canceled", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			if mode == "canceled" {
				ctx, cancel = context.WithCancel(t.Context())
				cancel()
			} else {
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
			}
			got, err := g.initialRequiredCheckAuthority(ctx, "owner/repo", "main")
			if !hasCode(err, "provider_unavailable") || !errors.Is(err, ctx.Err()) || got.State != "unproven" || len(got.Checks) != 0 {
				t.Fatalf("cached cancellation: %+v %v", got, err)
			}
			out, err := g.ObserveCIGate(ctx, target, "main")
			if !errors.Is(err, ctx.Err()) || out.State != "unproven" || out.Reason == "ci_required_context_capacity" || calls.Load() != 2 {
				t.Fatalf("cancellation masked by capacity: %+v %v calls=%d", out, err, calls.Load())
			}
		})
	}
	// Cancellation neither invalidates nor consumes the shared entry.
	got, err := g.initialRequiredCheckAuthority(t.Context(), "owner/repo", "main")
	if err != nil || got.State != "complete" || !slices.Equal(got.Checks, authority.Checks) || calls.Load() != 2 {
		t.Fatalf("live cache lost: %+v %v calls=%d", got, err, calls.Load())
	}
}

// A second cohort can intentionally reuse the first cohort's recent initial
// authority, but neither sequential nor prepared members may publish green
// after a new security requirement appears. Both final live reads must refuse.
func TestInitialAuthorityReuseAcrossCohortsRejectsNewSecurityRequirement(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		t.Run(map[bool]string{false: "sequential", true: "prepared"}[prepared], func(t *testing.T) {
			var expanded atomic.Bool
			var protection atomic.Int64
			g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/repos/owner/repo/branches/main/protection" {
					return false
				}
				protection.Add(1)
				checks := []map[string]any{{"context": "build", "app_id": 10}}
				if expanded.Load() {
					checks = append(checks, map[string]any{"context": "security", "app_id": 10})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"required_status_checks": map[string]any{"strict": true, "contexts": []string{}, "checks": checks}})
				return true
			})
			g.authorityReuse = initialAuthorityReuse
			first, err := g.NewCIGateCohort(t.Context(), targets, "main")
			if err != nil {
				t.Fatal(err)
			}
			defer first.Close()
			for _, target := range targets {
				o, err := first.ObserveCIGate(t.Context(), target, "main")
				if err != nil || o.State != "satisfied" {
					t.Fatalf("first cohort green: %+v %v", o, err)
				}
			}
			first.Close()
			before := protection.Load()
			if before != 3 {
				t.Fatalf("first cohort protection reads=%d want 3", before)
			}
			expanded.Store(true)
			second, err := g.NewCIGateCohort(t.Context(), targets, "main")
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close()
			if prepared {
				if err = second.PrepareBatched(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			for _, target := range targets {
				o, err := second.ObserveCIGate(t.Context(), target, "main")
				if err != nil || o.State != "unproven" || o.Reason != "ci_observation_changed" || o.Assessment.State != "satisfied" || !slices.Equal(o.Authority.Checks, []RequiredCheck{{Context: "build", AppID: 10}}) {
					t.Fatalf("cached provisional build credited: %+v %v", o, err)
				}
			}
			if got := protection.Load() - before; got != 2 {
				t.Fatalf("second cohort live protection reads=%d want 2, initial read must be reused", got)
			}
		})
	}
}

func TestAssessRequiredCICachedAuthorityRechecksOnlyTerminalFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status, authorityChange, want, reason string
		warm                                        bool
		wantReads                                   int
	}{
		{"removed", "failure", "removed", "unproven", "ci_observation_changed", true, 1},
		{"unchanged", "failure", "", "failed", "ci_required_checks_failed", true, 1},
		{"unavailable", "failure", "unavailable", "unproven", "ci_observation_changed", true, 1},
		{"canceled", "failure", "canceled", "unproven", "ci_observation_changed", true, 1},
		{"fresh-failed", "failure", "", "failed", "ci_required_checks_failed", false, 1},
		{"cached-pending", "pending", "", "pending", "ci_required_checks_pending", true, 0},
		{"cached-unproven", "success", "", "unproven", "ci_required_checks_unproven", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const protection = "/repos/owner/repo/branches/main/protection"
			const statuses = "/repos/owner/repo/commits/" + candidateMerge + "/statuses"
			f := &ciObservationFixture{t: t, counts: map[string]int{}}
			if tc.name == "cached-unproven" {
				// A valid status and wrong-app check cannot establish required App origin.
				f.mode = "wrong_app"
			}
			var change atomic.Bool
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == protection && change.Load() && tc.authorityChange != "" {
					rec := httptest.NewRecorder()
					f.serve(rec, r)
					if rec.Code != http.StatusOK {
						t.Error("unexpected fixture response", rec.Code)
					}
					switch tc.authorityChange {
					case "removed":
						_, _ = w.Write([]byte(`{"required_status_checks":null}`))
					case "unavailable":
						http.Error(w, "private provider failure", 503)
					case "canceled":
						cancel()
						<-r.Context().Done()
					}
					return
				}
				if r.URL.Path == statuses {
					rec := httptest.NewRecorder()
					f.serve(rec, r)
					if rec.Code != http.StatusOK {
						t.Error("unexpected fixture status", rec.Code)
					}
					status := ciStatusFixture(61)
					status["context"], status["state"] = "build", tc.status
					_ = json.NewEncoder(w).Encode([]map[string]any{status})
					return
				}
				f.serve(w, r)
			}))
			defer server.Close()
			g := testGitHub(server, "synthetic-ci-observation-token")
			f.g = g
			g.authorityReuse = initialAuthorityReuse
			if tc.warm {
				a, err := g.RequiredCheckAuthority(t.Context(), "owner/repo", "main")
				if err != nil || a.State != "complete" || len(a.Checks) != 1 {
					t.Fatalf("warming authority: %+v %v", a, err)
				}
			}
			_, before := f.snapshot()
			change.Store(true)
			o, err := g.ObserveCIGate(ctx, ciObservationTarget(), "main")
			if o.State != tc.want || o.Reason != tc.reason {
				t.Fatalf("observation %+v error %v", o, err)
			}
			switch tc.authorityChange {
			case "unavailable":
				if !hasCode(err, "provider_unavailable") {
					t.Fatalf("authority read failure lost: %v", err)
				}
			case "canceled":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("authority cancellation lost: %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			_, after := f.snapshot()
			if got := after[protection] - before[protection]; got != tc.wantReads {
				t.Fatalf("protection reads=%d want %d", got, tc.wantReads)
			}
			if tc.warm && tc.status == "failure" && o.Assessment.State != "failed" {
				t.Fatal("original failed evidence was overwritten")
			}
			if tc.authorityChange == "removed" {
				// The successful live bracket updated the cache. The next
				// observation recognizes no requirements without fake CI facts.
				o, err = g.ObserveCIGate(t.Context(), ciObservationTarget(), "main")
				if err != nil || o.State != "not_required" || o.Results != nil || len(o.Authority.Checks) != 0 {
					t.Fatalf("removed checks not reflected: %+v %v", o, err)
				}
			}
		})
	}
}

func TestAssessRequiredCICohortRechecksEarlierAuthorityOnFailure(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		for _, warm := range []bool{false, true} {
			for _, removed := range []bool{false, true} {
				t.Run(fmt.Sprintf("prepared=%t/warm=%t/removed=%t", prepared, warm, removed), func(t *testing.T) {
					var protection atomic.Int64
					g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
						switch r.URL.Path {
						case "/repos/owner/repo/branches/main/protection":
							// The first live authority is genuine and the sole
							// requirement can be removed while readers share it.
							if protection.Add(1) > 1 && removed {
								_, _ = w.Write([]byte(`{"required_status_checks":null}`))
							} else {
								_, _ = w.Write([]byte(`{"required_status_checks":{"strict":true,"contexts":[],"checks":[{"context":"build","app_id":10}]}}`))
							}
							return true
						case "/repos/owner/repo/commits/" + candidateMerge + "/statuses":
							status := ciStatusFixture(61)
							status["context"], status["state"] = "build", "failure"
							_ = json.NewEncoder(w).Encode([]map[string]any{status})
							return true
						}
						return false
					})
					g.authorityReuse = initialAuthorityReuse
					if warm {
						a, err := g.RequiredCheckAuthority(t.Context(), targets[0].Repository, "main")
						if err != nil || a.State != "complete" || len(a.Checks) != 1 {
							t.Fatal("failed to warm exact initial authority", a, err)
						}
					}
					before := protection.Load()
					c, err := g.NewCIGateCohort(t.Context(), targets, "main")
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					if prepared {
						if err = c.PrepareBatched(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					for i, target := range targets {
						reads := protection.Load()
						o, err := c.ObserveCIGate(t.Context(), target, "main")
						want := "failed"
						if removed && (warm || i > 0) {
							want = "unproven"
						}
						if err != nil || o.State != want || o.Assessment.State != "failed" || want == "unproven" && o.Reason != "ci_observation_changed" {
							t.Fatalf("member %d: wanted %s from failed facts, got %+v %v", i, want, o, err)
						}
						if prepared && protection.Load() != reads {
							t.Fatal("prepared result consumption repeated the authority read")
						}
						if !prepared && protection.Load()-reads != 1 {
							t.Fatal("sequential member must perform exactly one initial or recheck read", protection.Load()-reads)
						}
					}
					// Cold first member reads live once; later shared member
					// rechecks once. Warm cache needs each member's recheck.
					if got := protection.Load() - before; got != 2 {
						t.Fatalf("authority reads=%d want 2", got)
					}
				})
			}
		}
	}
}
