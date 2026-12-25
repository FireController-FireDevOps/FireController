package client_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func TestJobWithBlockersPreservesStrictUnderlyingRead(t *testing.T) {
	valid := client.JobWaitView{Job: validCurrentJob(), Blockers: []jobblocker.Entry{{ID: "wait-one", Kind: "text", Text: "Finish assessment."}}}
	for _, kind := range []string{"valid", "missing", "duplicate", "unknown", "wrong-job", "null"} {
		t.Run(kind, func(t *testing.T) {
			raw, _ := json.Marshal(valid)
			payload := string(raw)
			switch kind {
			case "missing":
				payload = payload[:strings.Index(payload, `,"blockers":`)] + "}"
			case "duplicate":
				payload = strings.Replace(payload, `{"id":"wait-one","kind":"text","text":"Finish assessment."}`, `{"id":"wait-one","kind":"text","text":"one"},{"id":"wait-one","kind":"text","text":"two"}`, 1)
			case "unknown":
				payload = strings.Replace(payload, `"kind":"text"`, `"attempt":5,"kind":"text"`, 1)
			case "wrong-job":
				payload = strings.Replace(payload, `"id":"job-one"`, `"id":"job-two"`, 1)
			case "null":
				payload = strings.Replace(payload, `[{"id":"wait-one","kind":"text","text":"Finish assessment."}]`, `null`, 1)
			}
			c, n := progressResponseClient(t, payload)
			got, err := c.JobWithBlockers(t.Context(), "job-one")
			if kind == "valid" {
				if err != nil || len(got.Blockers) != 1 {
					t.Fatal(got, err)
				}
			} else {
				checkError(t, err, "invalid_response")
			}
			if n.Load() != 1 {
				t.Fatal("unexpected read fanout", n.Load())
			}
		})
	}
}

func TestJobWithBlockersAcceptsOnlyBoundedRecoverySet(t *testing.T) {
	for _, count := range []int{jobblocker.MaxReadableEntries, jobblocker.MaxReadableEntries + 1} {
		view := client.JobWaitView{Job: validCurrentJob()}
		for i := 0; i < count; i++ {
			view.Blockers = append(view.Blockers, jobblocker.Entry{ID: fmt.Sprintf("wait-%d", i), Kind: jobblocker.Text, Text: "Retained request"})
		}
		raw, _ := json.Marshal(view)
		c, n := progressResponseClient(t, string(raw))
		got, err := c.JobWithBlockers(t.Context(), "job-one")
		if count > jobblocker.MaxReadableEntries {
			checkError(t, err, "invalid_response")
		} else if err != nil || len(got.Blockers) != count {
			t.Fatal(err, len(got.Blockers))
		}
		if n.Load() != 1 {
			t.Fatal("unexpected read fanout", n.Load())
		}
	}
}
