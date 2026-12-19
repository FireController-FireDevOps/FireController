package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newNamedWaitInMemoryFixture(t *testing.T, mode string, override func(*ciObservationFixture, *http.Request) *http.Response) *ciObservationFixture {
	t.Helper()
	f := &ciObservationFixture{t: t, mode: mode, counts: map[string]int{}}
	f.g = &GitHub{token: "synthetic-ci-observation-token", baseURL: "http://127.0.0.1:1",
		httpClient: &http.Client{Transport: namedRuntimeRoundTrip(func(req *http.Request) (*http.Response, error) {
			if override != nil {
				if response := override(f, req); response != nil {
					return response, nil
				}
			}
			out := httptest.NewRecorder()
			f.serve(out, req)
			return out.Result(), nil
		})}}
	return f
}

func TestNamedWaitCollectorRechecksFreshAuthorityAndReusesAttempt(t *testing.T) {
	for _, tc := range []struct {
		mode                        string
		wantProof, wantErr          bool
		wantAuthority, wantAttempts int
		wantReaderReads             int
	}{
		// GitHub records pull_request runs on the PR head: with head results the
		// gate read's attempt is reused, with test-merge results the head is read too.
		{"fallback", true, false, 6, 2, 2},
		{"merge", true, false, 6, 4, 2},
		{"named_wait_between_snapshots_authority_moves", false, false, 6, 4, 2},
		{"named_wait_second_authority_moves", false, false, 4, 2, 2},
		{"named_wait_final_authority_moves", false, false, 6, 4, 2},
		{"partial_merge", false, true, 1, 0, 1},
		{"named_wait_reader_mismatch", false, false, 0, 0, 1},
		{"named_wait_reader_moves", false, false, 6, 4, 2},
		{"named_wait_reader_wrong_kind", false, false, 0, 0, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newNamedWaitInMemoryFixture(t, tc.mode, nil)
			request := namedWaitRequest{target: ciObservationTarget(), gate: "main", merge: candidateMerge,
				selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
			identity := namedWaitIdentity{job: 70, check: 1070, suite: 40}
			proof, ok, err := f.g.observeSuccessfulNamedWait(t.Context(), request, identity)
			if ok != tc.wantProof || (err != nil) != tc.wantErr || (ok && proof.witness.exact.JobID != identity.job) {
				t.Fatalf("named proof ok=%v err=%v", ok, err)
			}
			_, counts := f.snapshot()
			if counts["/repos/owner/repo/branches/main/protection"] != tc.wantAuthority ||
				counts["/repos/owner/repo/rules/branches/main"] != tc.wantAuthority ||
				counts[actionsJobsPath] != tc.wantAttempts || counts["/user"] != tc.wantReaderReads {
				t.Fatalf("unexpected authority or attempt collection counts: %v", counts)
			}
			if tc.mode == "named_wait_between_snapshots_authority_moves" {
				observed := newNamedWaitInMemoryFixture(t, tc.mode, nil)
				first, last, err := observed.g.namedWaitObservations(t.Context(), request)
				if err != nil || first.State != "satisfied" || last.State != "satisfied" || !first.Authority.Strict || last.Authority.Strict {
					t.Fatalf("expected two locally consistent observations, first=%q second=%q err=%v", first.State, last.State, err)
				}
				last.Authority.Strict = first.Authority.Strict
				if _, ok := qualifySuccessfulNamedWait(first, last, request, identity); !ok {
					t.Fatal("changing only the second snapshot's strict policy back should restore qualification")
				}
			}
		})
	}
}

func TestNamedWaitCollectorRechecksComparisonAfterHeadEvidence(t *testing.T) {
	for _, mode := range []string{"moved", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			rechecked := false
			f := newNamedWaitInMemoryFixture(t, "merge", func(f *ciObservationFixture, req *http.Request) *http.Response {
				_, counts := f.snapshot()
				// The second head-keyed attempt has already been collected.
				// PR metadata and required-check authority still report the
				// original selection; the independent base check must win.
				if req.URL.Path != candidateBranchPath || counts[actionsJobsPath] < 4 {
					return nil
				}
				rechecked = true
				out := httptest.NewRecorder()
				if mode == "unknown" {
					http.NotFound(out, req)
				} else {
					branch := candidateBranchFixture()
					branch["commit"].(map[string]any)["sha"] = strings.Repeat("d", 40)
					_ = json.NewEncoder(out).Encode(branch)
				}
				return out.Result()
			})
			request := namedWaitRequest{target: ciObservationTarget(), gate: "main", merge: candidateMerge,
				selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
			identity := namedWaitIdentity{job: 70, check: 1070, suite: 40}
			proof, ok, err := f.g.observeSuccessfulNamedWait(t.Context(), request, identity)
			if err != nil || ok || proof.witness != nil || !rechecked {
				t.Fatalf("wanted no witness after a final comparison recheck: ok=%v rechecked=%v err=%v", ok, rechecked, err)
			}
		})
	}
}

func TestNamedWaitCollectorRechecksLatestRunAcrossSuites(t *testing.T) {
	for _, fixture := range []string{"merge", "fallback"} {
		for _, changed := range []bool{false, true} {
			name := fixture + "/stable"
			if changed {
				name = fixture + "/newer-suite"
			}
			t.Run(name, func(t *testing.T) {
				rechecked := false
				f := newNamedWaitInMemoryFixture(t, fixture, func(f *ciObservationFixture, req *http.Request) *http.Response {
					_, counts := f.snapshot()
					// Only the last exact-head walk, after the second named
					// snapshot's final policy check, sees the new suite. The
					// current attempt and selected suite remain unchanged.
					if req.URL.Path != actionsRunsPath || req.URL.Query().Get("head_sha") != candidateHead ||
						req.URL.Query().Get("check_suite_id") != "" ||
						counts["/repos/owner/repo/branches/main/protection"] != 6 {
						return nil
					}
					rechecked = true
					rows := []map[string]any{f.run(50, candidateHead), f.run(60, candidateHead)}
					if changed {
						rows = append(rows, f.run(51, candidateHead))
					}
					out := httptest.NewRecorder()
					_ = json.NewEncoder(out).Encode(actionsEnvelope("workflow_runs", rows, len(rows)))
					return out.Result()
				})
				request := namedWaitRequest{target: ciObservationTarget(), gate: "main", merge: candidateMerge,
					selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
				identity := namedWaitIdentity{job: 70, check: 1070, suite: 40}
				proof, ok, err := f.g.observeSuccessfulNamedWait(t.Context(), request, identity)
				if err != nil || ok == changed || (proof.witness != nil) != ok || !rechecked {
					t.Fatalf("expected final exact-head inventory check: changed=%v proof=%v rechecked=%v err=%v", changed, ok, rechecked, err)
				}
			})
		}
	}
}

func TestNamedWaitCollectorRechecksLiveComparisonAfterFinalInventory(t *testing.T) {
	for _, fixture := range []string{"merge", "fallback"} {
		for _, changed := range []bool{false, true} {
			name := fixture + "/stable"
			if changed {
				name = fixture + "/base-moves-during-inventory"
			}
			t.Run(name, func(t *testing.T) {
				finalInventory, checkedAfter := false, false
				f := newNamedWaitInMemoryFixture(t, fixture, func(f *ciObservationFixture, req *http.Request) *http.Response {
					_, counts := f.snapshot()
					if req.URL.Path == actionsRunsPath && req.URL.Query().Get("head_sha") == candidateHead &&
						req.URL.Query().Get("check_suite_id") == "" &&
						counts["/repos/owner/repo/branches/main/protection"] == 6 {
						finalInventory = true
					}
					// The last inventory still carries the old attribution.
					// Only the independent live base witness now changes.
					if !finalInventory || req.URL.Path != candidateBranchPath {
						return nil
					}
					checkedAfter = true
					if !changed {
						return nil
					}
					out := httptest.NewRecorder()
					branch := candidateBranchFixture()
					branch["commit"].(map[string]any)["sha"] = strings.Repeat("d", 40)
					_ = json.NewEncoder(out).Encode(branch)
					return out.Result()
				})
				request := namedWaitRequest{target: ciObservationTarget(), gate: "main", merge: candidateMerge,
					selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
				identity := namedWaitIdentity{job: 70, check: 1070, suite: 40}
				proof, ok, err := f.g.observeSuccessfulNamedWait(t.Context(), request, identity)
				if err != nil || ok == changed || (proof.witness != nil) != ok || !checkedAfter {
					t.Fatalf("expected live comparison after final inventory: moved=%v proof=%v checkedAfter=%v err=%v", changed, ok, checkedAfter, err)
				}
			})
		}
	}
}
