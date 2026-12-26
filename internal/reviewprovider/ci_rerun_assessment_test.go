package reviewprovider

import (
	"testing"
	"time"
)

func addRetainedAttemptCheck(f *ciAssessmentFixture, conclusion string) {
	old := f.Inventory.Checks[0]
	old.ID = 301 // The historical ID is deliberately higher than the current ID.
	old.Status, old.Conclusion = "completed", conclusion
	old.CompletedAt = f.Inventory.ObservedAt.Add(-time.Hour)
	old.StartedAt = old.CompletedAt.Add(-time.Minute)
	f.Inventory.Checks = append(f.Inventory.Checks, old)
}

func TestAssessRequiredCISameSuiteRerunUsesExactCurrentAttempt(t *testing.T) {
	for _, test := range []struct{ currentStatus, currentConclusion, oldConclusion, want string }{
		{"completed", "success", "failure", "satisfied"},
		{"completed", "failure", "success", "failed"},
		{"queued", "", "success", "pending"},
	} {
		for _, reverse := range []bool{false, true} {
			f := requiredCIFixture()
			setCIJobState(&f, test.currentStatus, test.currentConclusion)
			addRetainedAttemptCheck(&f, test.oldConclusion)
			if reverse {
				f.Inventory.Checks[0], f.Inventory.Checks[1] = f.Inventory.Checks[1], f.Inventory.Checks[0]
			}
			before := string(fixtureJSON(t, f))
			got, err := f.assess()
			if err != nil || got.State != test.want || len(got.Checks) != 1 || got.Checks[0].CheckRunID != 300 || got.Checks[0].RunID != 80 || got.Checks[0].RunAttempt != 2 {
				t.Fatal("retained same-suite attempt replaced exact current job", test, reverse, got, err)
			}
			if string(fixtureJSON(t, f)) != before {
				t.Fatal("selection rewrote retained attempt facts")
			}
		}
	}
}

func TestAssessRequiredCISameSuiteRerunCannotGuessMissingOrAmbiguousCurrentness(t *testing.T) {
	cases := map[string]func(*ciAssessmentFixture){
		"missing current jobs":       func(f *ciAssessmentFixture) { f.Attempts[0].Jobs = []ActionsJob{} },
		"unproven current attempt":   func(f *ciAssessmentFixture) { f.Attempts[0].State = "unproven"; f.Attempts[0].Jobs = []ActionsJob{} },
		"first attempt duplicates":   func(f *ciAssessmentFixture) { f.Actions.Runs[0].RunAttempt = 1; f.Attempts[0].RunAttempt = 1 },
		"unknown historical suite":   func(f *ciAssessmentFixture) { f.Inventory.Checks[1].SuiteID = 999 },
		"unrestricted different app": func(f *ciAssessmentFixture) { f.Authority.Checks[0].AppID = 0; f.Inventory.Checks[1].AppID = 401 },
		"unmatched pending check": func(f *ciAssessmentFixture) {
			f.Inventory.Checks[1].Status = "queued"
			f.Inventory.Checks[1].Conclusion = ""
			f.Inventory.Checks[1].CompletedAt = time.Time{}
		},
		"current job changed": func(f *ciAssessmentFixture) { f.Attempts[0].Jobs[0].Conclusion = "failure" },
		"two current matching jobs": func(f *ciAssessmentFixture) {
			job := f.Attempts[0].Jobs[0]
			job.ID = 501
			job.CheckRunID = 301
			job.Conclusion = "failure"
			f.Attempts[0].Jobs = append(f.Attempts[0].Jobs, job)
		},
		"manual workflow event": func(f *ciAssessmentFixture) {
			f.Actions.Runs[0].Event = "workflow_dispatch"
			f.Attempts[0].Event = "workflow_dispatch"
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			f := requiredCIFixture()
			addRetainedAttemptCheck(&f, "failure")
			edit(&f)
			got, err := f.assess()
			if err != nil || got.State != "unproven" {
				t.Fatal("rerun selection weakened current evidence guard", got, err)
			}
		})
	}
}

// Both runs belong to the same exact observed commit. The API's pull_request
// event cannot tell whether the current successful check ran source validation
// or only preserved a result from a metadata edit.
func TestAssessRequiredCIAmbiguousLateCrossRunRerun(t *testing.T) {
	for _, tc := range []struct {
		name       string
		editOlder  func(*ActionsHeadRun)
		editNewest func(*ciAssessmentFixture)
		want       string
	}{
		{"pending rerun", func(r *ActionsHeadRun) { r.Status, r.Conclusion = "queued", "" }, nil, "unproven"},
		{"failed rerun", func(r *ActionsHeadRun) { r.Conclusion = "failure" }, nil, "unproven"},
		{"older queued rerun still active", func(r *ActionsHeadRun) {
			r.Status, r.Conclusion = "queued", ""
			r.UpdatedAt = requiredCIFixture().Actions.Runs[0].CreatedAt.Add(-time.Second)
		}, nil, "unproven"},
		{"older in-progress rerun still active", func(r *ActionsHeadRun) {
			r.Status, r.Conclusion = "in_progress", ""
			r.UpdatedAt = requiredCIFixture().Actions.Runs[0].CreatedAt.Add(-time.Second)
		}, nil, "unproven"},
		{"second precision tie", func(r *ActionsHeadRun) {
			r.Conclusion = "failure"
			r.UpdatedAt = requiredCIFixture().Actions.Runs[0].CreatedAt
		}, nil, "unproven"},
		{"older first attempt", func(r *ActionsHeadRun) { r.RunAttempt, r.Conclusion = 1, "failure" }, nil, "satisfied"},
		{"different workflow", func(r *ActionsHeadRun) { r.WorkflowID++; r.Conclusion = "failure" }, nil, "satisfied"},
		{"non-PR event", func(r *ActionsHeadRun) { r.Event, r.Conclusion = "push", "failure" }, nil, "satisfied"},
		{"settled before later run", func(r *ActionsHeadRun) {
			r.Conclusion = "failure"
			r.UpdatedAt = requiredCIFixture().Actions.Runs[0].CreatedAt.Add(-time.Second)
		}, nil, "satisfied"},
		{"older successful rerun", func(*ActionsHeadRun) {}, nil, "satisfied"},
		{"newest gate already failed", func(r *ActionsHeadRun) { r.Conclusion = "failure" }, func(f *ciAssessmentFixture) {
			setCIJobState(f, "completed", "failure")
		}, "failed"},
		{"newest gate already pending", func(r *ActionsHeadRun) { r.Conclusion = "failure" }, func(f *ciAssessmentFixture) {
			setCIJobState(f, "queued", "")
		}, "pending"},
		{"legacy successful status cannot override", func(r *ActionsHeadRun) { r.Conclusion = "failure" }, func(f *ciAssessmentFixture) {
			addCIStatus(f, 60, "success")
		}, "unproven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := requiredCIFixture()
			older := f.Actions.Runs[0]
			older.ID, older.CheckSuiteID, older.RunNumber, older.RunAttempt = 70, 89, 11, 2
			older.CreatedAt = older.CreatedAt.Add(-time.Hour)
			tc.editOlder(&older)
			f.Actions.Runs = append(f.Actions.Runs, older)
			if tc.editNewest != nil {
				tc.editNewest(&f)
			}
			got, err := f.assess()
			if err != nil || got.State != tc.want || len(got.Checks) != 1 || got.Checks[0].RunID != 80 || got.Checks[0].RunAttempt != 2 {
				t.Fatalf("assess = %+v, %v, want %s and unchanged latest run identity", got, err, tc.want)
			}
			if tc.want == "unproven" && got.Checks[0].Reason != "ci_later_rerun_unproven" {
				t.Fatalf("check reason = %q", got.Checks[0].Reason)
			}
		})
	}
}

// The parent reducer conservatively retained both same-suite attempts. Reading
// that exact original result must not re-credit it under newer collection rules.
func TestValidRetainedRequiredCISameSuiteAmbiguity(t *testing.T) {
	f := requiredCIFixture()
	addRetainedAttemptCheck(&f, "failure")
	current, err := f.assess()
	if err != nil || current.State != "satisfied" {
		t.Fatal(current, err)
	}
	original := RequiredCIAssessment{Repository: f.Inventory.Repository, HeadSHA: f.Inventory.HeadSHA, State: "unproven", Reason: "ci_required_checks_unproven", Checks: []RequiredCIAssessmentCheck{{Context: "build", AppID: 400, State: "unproven", Reason: "ci_check_ambiguous"}}}
	before := string(fixtureJSON(t, f))
	if !ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, original) {
		t.Fatal("exact parent same-suite ambiguity rejected")
	}
	if string(fixtureJSON(t, f)) != before {
		t.Fatal("original inventory rewritten")
	}
	for _, edit := range []func(*RequiredCIAssessment){
		func(v *RequiredCIAssessment) { v.Checks[0].CheckRunID = 300 },
		func(v *RequiredCIAssessment) { v.Checks[0].Reason = "ci_unknown" },
		func(v *RequiredCIAssessment) { v.HeadSHA = f.Inventory.HeadSHA[:39] + "b" },
	} {
		changed := original
		changed.Checks = append([]RequiredCIAssessmentCheck(nil), original.Checks...)
		edit(&changed)
		if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, changed) {
			t.Fatal("changed parent facts accepted", changed)
		}
	}
	// Reversed skipped intervals are newly supported facts, not facts that the
	// original reducer could have admitted with its older conservative result.
	f.Inventory.Checks[1].Conclusion = "skipped"
	f.Inventory.Checks[1].StartedAt = f.Inventory.Checks[1].CompletedAt.Add(time.Second)
	if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, original) {
		t.Fatal("parent-only assessment accepted newly admitted timestamps")
	}
}

func TestValidRetainedRequiredCIOriginHoldWithCurrentRerunReduction(t *testing.T) {
	f := requiredCIFixture()
	addRetainedAttemptCheck(&f, "failure")
	addCIStatus(&f, 201, "success")
	current, err := f.assess()
	if err != nil || current.State != "satisfied" {
		t.Fatal(current, err)
	}
	original := current
	original.Checks = append([]RequiredCIAssessmentCheck(nil), current.Checks...)
	original.State, original.Reason = "unproven", "ci_required_checks_unproven"
	original.Checks[0].State, original.Checks[0].Reason = "unproven", "ci_status_origin_unproven"
	if !ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, original) {
		t.Fatal("previously accepted origin-only hold rejected with retained same-suite checks")
	}
	changed := original
	changed.Checks = append([]RequiredCIAssessmentCheck(nil), original.Checks...)
	changed.Checks[0].CheckRunID = 301
	if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, changed) {
		t.Fatal("historical check substituted for original current check")
	}
	// Cancelled reversed intervals became admissible only in the new reducer.
	// A conservative legacy hold cannot claim these newly admitted facts.
	f.Inventory.Checks[1].Conclusion = "cancelled"
	f.Inventory.Checks[1].StartedAt = f.Inventory.Checks[1].CompletedAt.Add(time.Second)
	if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, original) {
		t.Fatal("legacy hold accepted newly admitted cancellation timestamps")
	}
}

// A legacy positive cannot replace a current unproven assessment while
// retained consumers still present original assessments without projection.
func TestValidRetainedRequiredCILegacyCrossRunPositiveIsNotCurrentProof(t *testing.T) {
	f := requiredCIFixture()
	legacy, err := f.assess()
	if err != nil || legacy.State != "satisfied" {
		t.Fatal(legacy, err)
	}
	older := f.Actions.Runs[0]
	older.ID, older.CheckSuiteID, older.RunNumber, older.RunAttempt = 70, 89, 11, 2
	older.CreatedAt = older.CreatedAt.Add(-time.Hour)
	older.Conclusion = "failure"
	f.Actions.Runs = append(f.Actions.Runs, older)
	current, err := f.assess()
	if err != nil || current.State != "unproven" || current.Checks[0].Reason != "ci_later_rerun_unproven" {
		t.Fatal("legacy success overrode current ambiguous gate", current, err)
	}
	if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, legacy) {
		t.Fatal("unprojected historical positive accepted")
	}
	legacy.Checks[0].RunID = older.ID
	if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, legacy) {
		t.Fatal("different historical witness accepted")
	}
}

// A stale update on an active attempt is not terminal timing evidence, and a
// previously credited success must not survive as an immutable retained proof.
func TestValidRetainedRequiredCIActiveOlderRerunIsNotCurrentProof(t *testing.T) {
	for _, status := range []string{"queued", "in_progress", "waiting", "pending", "requested"} {
		t.Run(status, func(t *testing.T) {
			f := requiredCIFixture()
			legacy, err := f.assess()
			if err != nil || legacy.State != "satisfied" {
				t.Fatal(legacy, err)
			}
			older := f.Actions.Runs[0]
			older.ID, older.CheckSuiteID, older.RunNumber, older.RunAttempt = 70, 89, 11, 2
			older.CreatedAt = older.CreatedAt.Add(-time.Hour)
			older.UpdatedAt = f.Actions.Runs[0].CreatedAt.Add(-time.Second)
			older.Status, older.Conclusion = status, ""
			f.Actions.Runs = append(f.Actions.Runs, older)
			before := string(fixtureJSON(t, f))
			current, err := f.assess()
			if err != nil || current.State != "unproven" || current.Checks[0].Reason != "ci_later_rerun_unproven" {
				t.Fatal("active older rerun mistaken for historical terminal evidence", current, err)
			}
			if ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, legacy) {
				t.Fatal("retained positive accepted while older rerun is active")
			}
			if !ValidRetainedRequiredCIAssessment(f.Authority, f.Inventory, f.Actions, f.Attempts, current) {
				t.Fatal("exact conservative hold refused")
			}
			if string(fixtureJSON(t, f)) != before {
				t.Fatal("immutable facts rewritten")
			}
			// Only actual completed failure at that earlier time is superseded.
			f.Actions.Runs[1].Status, f.Actions.Runs[1].Conclusion = "completed", "failure"
			settled, err := f.assess()
			if err != nil || settled.State != "satisfied" {
				t.Fatal("terminal older failure incorrectly blocked later evidence", settled, err)
			}
		})
	}
}
