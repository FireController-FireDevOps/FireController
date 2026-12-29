package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCIWatchFailedResultRequiresPinnedSelection(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		for _, selection := range []string{"head", "test_merge", "wrong_head", "missing"} {
			name := selection
			if waiting {
				name += "_waiting"
			}
			t.Run(name, func(t *testing.T) {
				pin, response := ciWatchChangeSample()
				item := &response.Targets[0]
				if !waiting {
					pin.AfterObservationKey = ""
					item.WaitingForChange = false
					response.State = "failed"
					response.TimedOut = false
				}
				switch selection {
				case "test_merge":
					item.Selection = "test_merge"
					item.CICommitSHA = strings.Repeat("d", 40)
				case "wrong_head":
					item.CICommitSHA = strings.Repeat("d", 40)
				case "missing":
					item.Selection = ""
					item.CICommitSHA = ""
				}
				service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-FC-CI-Watch", "change-v3")
					if r.URL.Path == "/api/v1/instance" {
						handshake(w)
						return
					}
					write(w, 200, response)
				}))
				defer service.Close()
				got, err := newClient(t, service).WatchCI(t.Context(), []client.CIWatchTarget{pin}, 0)
				if selection == "wrong_head" || selection == "missing" {
					checkError(t, err, "invalid_response")
				} else if err != nil || !reflect.DeepEqual(got, response) {
					t.Fatal("valid pinned failure rejected", got, err)
				}
			})
		}
	}
}

func TestCIWatchOptionalFailureDetailsKeepPinnedVerdict(t *testing.T) {
	for _, mode := range []string{"plain", "single", "multiple", "unsolicited tests", "wrong gate", "wrong job URL", "invalid test", "missing workflow", "bad state", "plain bad state", "both malformed", "null tests", "bad required", "bad workflow", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			pin, response := ciWatchChangeSample()
			pin.AfterObservationKey = ""
			response.State, response.TimedOut = "failed", false
			pins := []client.CIWatchTarget{pin}
			row := client.CIWatchFailedJob{WorkflowID: 1, RunID: 2, RunAttempt: 1, JobID: 3, CheckRunID: 4, GateCheckRunID: 81, Name: "Build", URL: "https://github.com/owner/repo/actions/runs/2/job/3", Tests: []string{"TestExample"}}
			item := &response.Targets[0]
			item.WaitingForChange = false
			item.FailureDetailState = "available"
			switch mode {
			case "wrong gate":
				row.GateCheckRunID = 82
			case "wrong job URL":
				row.JobID = 5
			case "invalid test":
				row.Tests = []string{"invalid test"}
			case "multiple":
				row.Tests = nil
				item.FailureDetailState = "unavailable"
			}
			item.FailedJobTests = []client.CIWatchFailedJob{row}
			if mode == "multiple" || mode == "unsolicited tests" {
				second, other := pin, *item
				second.PullNumber, other.PullNumber = 3, 3
				pins = append(pins, second)
				response.Targets = append(response.Targets, other)
			}
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				plain := mode == "plain" || mode == "plain bad state"
				jobs, tests := !plain, !plain && len(pins) == 1
				if (r.Header.Get("X-FC-CI-Failed-Jobs") == "1") != jobs || (r.Header.Get("X-FC-CI-Failed-Tests") == "1") != tests {
					t.Error("wrong failure detail request")
				}
				w.Header().Set("X-FC-CI-Watch", "change-v3")
				body, _ := json.Marshal(response)
				raw := string(body)
				switch mode {
				case "bad state", "plain bad state", "both malformed":
					raw = strings.Replace(raw, `"failure_detail_state":"available"`, `"failure_detail_state":42`, 1)
					if mode == "both malformed" {
						raw = strings.Replace(raw, `"tests":["TestExample"]`, `"tests":null`, 1)
					}
				case "missing workflow":
					raw = strings.Replace(raw, `"workflow_id":1,`, "", 1)
				case "null tests", "bad required", "bad workflow", "duplicate":
					raw = strings.Replace(raw, `"tests":["TestExample"]`, `"tests":null`, 1)
					if mode == "bad required" {
						raw = strings.Replace(raw, `"selection":"head"`, `"selection":null`, 1)
					} else if mode == "bad workflow" {
						raw = strings.Replace(raw, `"checks":`, `"workflow_observations":[{}],"checks":`, 1)
					} else if mode == "duplicate" {
						raw = strings.Replace(raw, `"tests":null`, `"tests":null,"tests":null`, 1)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(raw))
			}))
			defer service.Close()
			c := newClient(t, service)
			watch := c.WatchCIWithFailedJobs
			if mode == "plain" || mode == "plain bad state" {
				watch = c.WatchCI
			}
			got, err := watch(t.Context(), pins, 0)
			if mode == "bad required" || mode == "bad workflow" || mode == "duplicate" {
				checkError(t, err, "invalid_response")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for i := range response.Targets {
				expected := &response.Targets[i]
				if mode != "single" && mode != "multiple" {
					expected.FailedJobTests = nil
					expected.FailureDetailState = "unavailable"
				}
				if mode == "plain" || mode == "plain bad state" {
					expected.FailureDetailState = ""
				}
			}
			if !reflect.DeepEqual(got, response) {
				t.Fatal("failure details changed verdict or lost binding", got)
			}
		})
	}
}
