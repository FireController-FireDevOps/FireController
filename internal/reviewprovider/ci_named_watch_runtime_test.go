package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type namedRuntimeRoundTrip func(*http.Request) (*http.Response, error)

func (f namedRuntimeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func NamedRuntimeFixture(t *testing.T) (*GitHub, func(bool, bool), func() int) {
	t.Helper()
	return namedRuntimeFixture(t, func() any {
		return []any{namedRuntimePullAssociation()}
	})
}

func namedRuntimePullAssociation() map[string]any {
	target := ciObservationTarget()
	return map[string]any{
		"number": target.PullNumber,
		"base": map[string]any{"sha": target.BaseSHA, "ref": target.BaseRef,
			"repo": map[string]any{"id": target.RepositoryID}},
		"head": map[string]any{"sha": target.HeadSHA},
	}
}

func namedRuntimeFixture(t *testing.T, associations func() any) (*GitHub, func(bool, bool), func() int) {
	t.Helper()
	fixture := &ciObservationFixture{t: t, mode: "merge", counts: map[string]int{}}
	active, closed := true, false
	var requests atomic.Int64
	g := &GitHub{token: "synthetic-ci-observation-token", baseURL: "http://127.0.0.1:1",
		httpClient: &http.Client{Transport: namedRuntimeRoundTrip(func(req *http.Request) (*http.Response, error) {
			requests.Add(1)
			// Windows wall time can otherwise give two instantaneous synthetic
			// provider reads the same observability timestamp.
			time.Sleep(time.Millisecond)
			out := httptest.NewRecorder()
			if req.URL.Path == "/repositories/20" {
				_ = json.NewEncoder(out).Encode(map[string]any{"id": 20, "full_name": "owner/repo", "default_branch": "main"})
				return out.Result(), nil
			}
			rec := httptest.NewRecorder()
			fixture.serve(rec, req)
			if rec.Code != http.StatusOK {
				return rec.Result(), nil
			}
			var item any
			if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			var change func(any)
			change = func(raw any) {
				switch o := raw.(type) {
				case []any:
					for _, v := range o {
						change(v)
					}
				case map[string]any:
					if o["id"] == float64(50) && o["event"] == "pull_request" {
						o["pull_requests"] = associations()
					}
					if active && (o["id"] == float64(50) || o["id"] == float64(70) || o["id"] == float64(1070)) {
						o["status"], o["conclusion"] = "in_progress", nil
						if _, ok := o["completed_at"]; ok {
							o["completed_at"] = nil
						}
					}
					if closed && o["number"] == float64(7) {
						o["state"] = "closed"
					}
					for _, v := range o {
						change(v)
					}
				}
			}
			change(item)
			_ = json.NewEncoder(out).Encode(item)
			return out.Result(), nil
		})}}
	return g, func(a, c bool) { active, closed = a, c }, func() int { return int(requests.Load()) }
}

func TestNamedRuntimeProvesActiveAndExactCompletion(t *testing.T) {
	g, state, _ := NamedRuntimeFixture(t)

	exact, proof, err := g.QualifyNamedWatchRegistration(t.Context(), ciObservationTarget(), CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, 112)
	if err != nil || !exact.Valid() || !proof.ConsumeExact(exact) {
		t.Fatalf("exact running job not qualified: %+v %v", exact, err)
	}
	if proof.ConsumeExact(exact) {
		t.Fatal("registration proof reused")
	}
	if _, ok, _ := g.QualifyNamedWatchSuccess(t.Context(), exact, 112); ok {
		t.Fatal("running job qualified as completed")
	}
	state(false, false)
	if _, ok, _ := g.QualifyNamedWatchSuccess(t.Context(), exact, 113); ok {
		t.Fatal("changed configured reader qualified")
	}
	wrong := exact
	wrong.Attempt++
	if _, ok, _ := g.QualifyNamedWatchSuccess(t.Context(), wrong, 112); ok {
		t.Fatal("changed exact attempt qualified")
	}
	success, ok, err := g.QualifyNamedWatchSuccess(t.Context(), exact, 112)
	if err != nil || !ok {
		t.Fatalf("exact successful current job not qualified: %v", err)
	}
	if _, ok := success.ConsumeExact(exact); !ok {
		t.Fatal("sealed success rejected")
	}
	state(false, true)
	closedProof, ok, err := g.QualifyNamedWatchSuccess(t.Context(), exact, 112)
	if err != nil || ok || closedProof != (NamedWaitSuccess{}) {
		t.Fatalf("closed comparison did not abstain cleanly: qualified=%t err=%v", ok, err)
	}
}

func TestNamedRuntimeAbstainsWithoutExactPRComparison(t *testing.T) {
	for name, invalid := range map[string]func(map[string]any) any{
		"null association":      func(_ map[string]any) any { return nil },
		"empty association":     func(_ map[string]any) any { return []any{} },
		"malformed association": func(_ map[string]any) any { return "unusable" },
		"another PR": func(row map[string]any) any {
			row["number"] = 8
			return []any{row}
		},
		"another base": func(row map[string]any) any {
			row["base"].(map[string]any)["sha"] = row["head"].(map[string]any)["sha"]
			return []any{row}
		},
		"ambiguous association": func(row map[string]any) any {
			return []any{row, row}
		},
	} {
		t.Run(name, func(t *testing.T) {
			invalidNow := true
			g, state, _ := namedRuntimeFixture(t, func() any {
				association := namedRuntimePullAssociation()
				if invalidNow {
					return invalid(association)
				}
				return []any{association}
			})
			target := ciObservationTarget()
			selector := CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}
			inventory, err := g.ActionsRunsForHead(t.Context(), target.Repository, target.RepositoryID, target.HeadSHA)
			if err != nil {
				t.Fatalf("optional metadata broke the ordinary Actions inventory: %v", err)
			}
			runCounts := make(map[int64]int)
			for _, run := range inventory.Runs {
				runCounts[run.ID]++
			}
			if len(runCounts) != 2 || runCounts[50] != 1 || runCounts[60] != 1 {
				t.Fatalf("ordinary Actions inventory changed: got run counts %v, want one each of 50 and 60", runCounts)
			}
			if exact, _, err := g.QualifyNamedWatchRegistration(t.Context(), target, selector, 112); err != nil || exact.Valid() {
				t.Fatalf("wanted clean abstention, got %+v %v", exact, err)
			}
			invalidNow = false
			exact, _, err := g.QualifyNamedWatchRegistration(t.Context(), target, selector, 112)
			if err != nil || !exact.Valid() {
				t.Fatalf("exact association refused: %+v %v", exact, err)
			}
			invalidNow = true
			state(false, false)
			if _, ok, err := g.QualifyNamedWatchSuccess(t.Context(), exact, 112); err != nil || ok {
				t.Fatalf("wanted clean settlement abstention, got %v %v", ok, err)
			}
		})
	}
}

func TestNamedRuntimeHandoffStartsAfterFinalProviderRead(t *testing.T) {
	g, state, _ := NamedRuntimeFixture(t)
	original := g.httpClient.Transport
	var lastReadAt time.Time
	g.httpClient.Transport = namedRuntimeRoundTrip(func(req *http.Request) (*http.Response, error) {
		res, err := original.RoundTrip(req)
		lastReadAt = time.Now()
		return res, err
	})
	exact, registration, err := g.QualifyNamedWatchRegistration(t.Context(), ciObservationTarget(), CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, 112)
	if err != nil || !exact.Valid() || registration.witness == nil || registration.witness.at.Before(lastReadAt) || !registration.ConsumeExact(exact) {
		t.Fatalf("expected registration handoff after final read: %v", err)
	}
	state(false, false)
	success, ok, err := g.QualifyNamedWatchSuccess(t.Context(), exact, 112)
	if err != nil || !ok || success.witness == nil || success.witness.observedAt.Before(lastReadAt) {
		t.Fatalf("expected success handoff after final read: %v", err)
	}
	if _, ok := success.ConsumeExact(exact); !ok {
		t.Fatal("fresh exact completion could not be handed off")
	}
}
