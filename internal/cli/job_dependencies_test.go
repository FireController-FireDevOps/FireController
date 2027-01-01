package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
)

func TestJobDependenciesCLITransport(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "dependency-cli")
	worker := f.worker(t, project, "Builder")
	type request struct {
		method, path, query, key, worker string
		body                             map[string]any
	}
	requests := make(chan request, 2)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			f.handler.ServeHTTP(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Idempotency-Key"), r.Header.Get("X-FC-Worker"), body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"job-target","revision":8,"outcome":"updated"}`))
	}))
	defer service.Close()
	profiles := mutationProfiles(t, f, service.URL, map[string][2]string{"builder": {project, worker}})
	for _, test := range []struct {
		name  string
		flags []string
		body  string
	}{
		{"omitted", []string{"--next", "Continue"}, `{"expected_revision":7,"progress":{"next":"Continue"}}`},
		{"job", []string{"--add-blocker", `{"kind":"job","job_id":"job-first"}`}, `{"expected_revision":7,"add_blocker":{"kind":"job","job_id":"job-first"}}`},
		{"ci", []string{`--add-blocker={"kind":"ci","pull_number":42}`}, `{"expected_revision":7,"add_blocker":{"kind":"ci","pull_number":42}}`},
		{"date", []string{"--status", "parked", "--add-blocker", `{"kind":"date","until":"2027-01-01T12:34:56Z"}`}, `{"expected_revision":7,"status":"parked","add_blocker":{"kind":"date","until":"2027-01-01T12:34:56Z"}}`},
		{"clear", []string{"--clear-blocker", "blocker-one", "--clear-reason", "Yes"}, `{"expected_revision":7,"clear_blocker":{"id":"blocker-one","reason":"Yes"}}`},
		{"quiet", []string{"--quiet-timeout-seconds", "3600", "--evidence", "proof:one"}, `{"expected_revision":7,"quiet_timeout_seconds":3600,"progress":{"evidence":["proof:one"]}}`},
		{"done when", []string{"--done-when", "People use it", "--needs-check", "true"}, `{"expected_revision":7,"done_when":"People use it","needs_check":true}`},
		{"result", []string{"--status", "completed", "--result", "Built", "--how-checked", "Ran it"}, `{"expected_revision":7,"status":"completed","result":{"delivered":"Built","how_checked":"Ran it"}}`},
		{"done", []string{"--status", "completed", "--result", "Built", "--change-size", "small", "--what-changed", "Faster"}, `{"expected_revision":7,"status":"completed","what_changed":{"title":"Faster","body":"","size":"small"},"result":{"delivered":"Built"}}`},
		{"dropped", []string{"--drop", "replaced", "--replaced-by", "job-next", "--drop-note", "It does both"}, `{"expected_revision":7,"dropped":{"reason":"replaced","note":"It does both","replaced_by":"job-next"}}`},
		{"approved work", []string{"--approved-work", ""}, `{"expected_revision":7,"approved_work":""}`},
		{"hide from visitors", []string{"--show-visitors", "false"}, `{"expected_revision":7,"show_visitors":false}`},
		{"check off", []string{"--needs-check", "false", "--check-off-reason", "Obsolete"}, `{"expected_revision":7,"needs_check":false,"check_off_reason":"Obsolete"}`},
		{"check", []string{"--check-matches", "false", "--check-note", "A part is missing"}, `{"expected_revision":7,"check":{"matches":false,"note":"A part is missing"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"jobs", "update", "job-target", "--expect-revision", "7", "--key", "dependency-key"}, test.flags...)
			code, out, diagnostic := mutationInvoke(t, profiles, "builder", args...)
			if code != cli.ExitSuccess || diagnostic != "" || !strings.Contains(out, `"revision":8`) {
				t.Fatalf("CLI failed: %d %s %s", code, out, diagnostic)
			}
			var got request
			select {
			case got = <-requests:
			default:
				t.Fatal("CLI succeeded without sending the update")
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(test.body), &want); err != nil {
				t.Fatal(err)
			}
			if got.method != http.MethodPatch || got.path != "/api/v1/projects/"+project+"/jobs/job-target" || got.query != "" || got.key != "dependency-key" || got.worker != worker || !reflect.DeepEqual(got.body, want) {
				t.Fatalf("unexpected transport: %+v; want body %s", got, test.body)
			}
			if len(requests) != 0 {
				t.Fatal("unexpected extra operation")
			}
		})
	}
}

func TestJobDependenciesCLIInvalidBeforeCredentials(t *testing.T) {
	base := []string{"jobs", "update", "job-target", "--expect-revision", "7", "--key", "dependency-key"}
	cases := [][]string{
		{"--add-blocker"},
		{"--blocked-by", "job-first"},
		{"--add-blocker", `{"kind":"ci","pull_number":0}`},
		{"--add-blocker", `{"kind":"text","text":""}`},
		{"--add-blocker", `{"kind":"person","text":"A question"}`},
		{"--add-blocker", `{"kind":"job","job_id":"job-first","text":"extra"}`},
		{"--add-blocker", `{"kind":"job","job_id":"job-first"}`, "--clear-blocker", "blocker-one"},
		{"--clear-reason", "Reason"},
		{"--quiet-timeout-seconds", "-1"},
		{"--needs-check", "yes"},
		{"--show-visitors", "yes"},
		{"--how-checked", "Ran it"},
		{"--check-off-reason", "Obsolete"},
		{"--check-matches", "true"},
		{"--drop", "bored"},
	}
	for _, flags := range cases {
		args := append(append([]string{}, base...), flags...)
		code, out, diagnostic := run(append([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json"}, args...), nil)
		if code != cli.ExitUsage || out != "" || !strings.Contains(diagnostic, "invalid_arguments") {
			t.Fatalf("invalid dependency input reached credentials: %q: %d %s", flags, code, diagnostic)
		}
	}
	for missing, flags := range map[string][]string{
		"--drop-note":   {"--drop", "other"},
		"--replaced-by": {"--drop", "replaced"},
	} {
		args := append([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json"}, append(append([]string{}, base...), flags...)...)
		if code, _, diagnostic := run(args, nil); code != cli.ExitUsage || !strings.Contains(diagnostic, missing) {
			t.Fatalf("a drop didn't say what it is missing: %q: %d %s", flags, code, diagnostic)
		}
	}
	for _, args := range [][]string{
		{"jobs", "update", "job-target", "--add-blocker", `{"kind":"job","job_id":"job-first"}`, "--key", "key"},
		{"jobs", "update", "job-target", "--add-blocker", `{"kind":"job","job_id":"job-first"}`, "--expect-revision", "7"},
		{"jobs", "update", "job-target", "--add-blocker", `{"kind":"job","job_id":"job-first"}`, "--expect-revision", "0", "--key", "key"},
		{"jobs", "update", "job-target", "--add-blocker", `{"kind":"job","job_id":"job-first"}`, "--expect-revision", "9223372036854775807", "--key", "key"},
	} {
		code, out, diagnostic := run(append([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json"}, args...), nil)
		if code != cli.ExitUsage || out != "" || !strings.Contains(diagnostic, "invalid_arguments") {
			t.Fatalf("missing/invalid mutation guard reached credentials: %q: %d %s", args, code, diagnostic)
		}
	}
}

func TestJobDependenciesCLIOfflineHelp(t *testing.T) {
	code, out, diagnostic := run([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json", "jobs", "update", "--help"}, nil)
	if code != cli.ExitSuccess || diagnostic != "" {
		t.Fatalf("help accessed credentials: %d %s", code, diagnostic)
	}
	var help struct {
		Optional  []string `json:"optional"`
		Semantics []string `json:"semantics"`
	}
	if err := json.Unmarshal([]byte(out), &help); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(help.Optional, " ") + " " + strings.Join(help.Semantics, " ")
	for _, want := range []string{"--add-blocker JSON", "--clear-blocker BLOCKER_ID", "--clear-reason TEXT", "--quiet-timeout-seconds SECONDS"} {
		if !strings.Contains(text, want) {
			t.Errorf("help missing %q", want)
		}
	}
}
