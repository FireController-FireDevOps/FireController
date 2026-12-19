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
	if _, ok, _ := g.QualifyNamedWatchSuccess(t.Context(), exact, 112); ok {
		t.Fatal("closed comparison delivered success")
	}
}
