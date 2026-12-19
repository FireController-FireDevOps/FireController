package reviewprovider

import "testing"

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
			f := newCIObservationFixture(t, tc.mode)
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
				observed := newCIObservationFixture(t, tc.mode)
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
