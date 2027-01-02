package reviewprovider

import (
	"path/filepath"
	"testing"
)

func TestSavedChecksSeparateReadingFromGateEligibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool
	}{
		{"failed check", true},
		{"a second failure", true},
		{"success", false},
		{"unknown conclusion", false},
		{"malformed time", false},
		{"wrong head", false},
		{"bad identity later", false},
		{"reversed success later", false},
		{"repeated ID", false},
		{"wrong count", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := NewGitHub("synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "saved.gob")
			g.LoadConditional(path)
			first, second := ciCheckFixture(1), ciCheckFixture(2)
			first["name"] = "develop-contains-head report"
			first["completed_at"] = "2026-01-01T00:00:00Z"
			first["conclusion"] = "failure"
			total := 2
			switch tc.name {
			case "a second failure":
				second["conclusion"], second["completed_at"] = "failure", first["completed_at"]
			case "success":
				first["conclusion"] = "success"
			case "unknown conclusion":
				first["conclusion"] = "unknown"
			case "malformed time":
				first["started_at"] = "not a time"
			case "wrong head":
				first["head_sha"] = "wrong"
			case "bad identity later":
				second["app"] = nil
			case "reversed success later":
				second["completed_at"] = first["completed_at"]
			case "repeated ID":
				second["id"] = first["id"]
			case "wrong count":
				total++
			}
			g.RememberReply("/repos/owner/repo/commits/"+ciHead+"/check-runs?filter=all&page=1&per_page=100", ciJSON(ciEnvelope([]map[string]any{first, second}, total)))
			if err := g.SaveConditional(); err != nil {
				t.Fatal(err)
			}
			got, err := ReadSavedReplies(t.Context(), path)
			if err != nil || len(got) != 1 || got[0].Kind != "check_runs" || got[0].Read+got[0].Refused != 1 || (got[0].Read == 1) != tc.read {
				t.Fatalf("saved check results %+v, %v", got, err)
			}
		})
	}
}

func TestSavedJobsSeparateReadingFromGateEligibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool
	}{
		{"failed job", true},
		{"second failure", true},
		{"success", false},
		{"invalid time", false},
		{"wrong attempt", false},
		{"bad identity later", false},
		{"reversed success later", false},
		{"duplicate check", false},
		{"duplicate job", false},
		{"wrong count", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := NewGitHub("synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "saved.gob")
			g.LoadConditional(path)
			first, second := actionsJobFixture(70), actionsJobFixture(71)
			first["name"] = "develop-contains-head report"
			first["completed_at"] = "2026-01-01T00:00:00Z"
			first["conclusion"] = "failure"
			total := 2
			switch tc.name {
			case "second failure":
				second["conclusion"], second["completed_at"] = "failure", first["completed_at"]
			case "success":
				first["conclusion"] = "success"
			case "invalid time":
				first["completed_at"] = "invalid"
			case "wrong attempt":
				first["run_attempt"] = 1
			case "bad identity later":
				second["head_sha"] = "wrong"
			case "reversed success later":
				second["completed_at"] = first["completed_at"]
			case "duplicate check":
				second["check_run_url"] = first["check_run_url"]
			case "duplicate job":
				second["id"] = first["id"]
			case "wrong count":
				total++
			}
			g.RememberReply(actionsJobsPath+"?page=1&per_page=100", ciJSON(actionsEnvelope("jobs", []map[string]any{first, second}, total)))
			if err := g.SaveConditional(); err != nil {
				t.Fatal(err)
			}
			got, err := ReadSavedReplies(t.Context(), path)
			if err != nil || len(got) != 1 || got[0].Kind != "actions_jobs" || got[0].Read+got[0].Refused != 1 || (got[0].Read == 1) != tc.read {
				t.Fatalf("saved job results %+v, %v", got, err)
			}
		})
	}
}
