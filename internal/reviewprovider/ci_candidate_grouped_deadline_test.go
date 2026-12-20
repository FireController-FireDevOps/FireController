package reviewprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestGroupedCICandidatesShareOneEnclosingDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		want := start.Add(15 * time.Second)
		first := ciObservationTarget()
		second := first
		second.PullNumber++
		pull, err := json.Marshal(candidatePullFixture())
		if err != nil {
			t.Fatal(err)
		}
		var reads int
		g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{
			Transport: actionsRoundTrip(func(req *http.Request) (*http.Response, error) {
				deadline, ok := req.Context().Deadline()
				if !ok || !deadline.Equal(want) {
					t.Fatalf("read %d deadline = %v, want the original grouped deadline %v", reads, deadline, want)
				}
				reads++
				switch reads {
				case 1:
					time.Sleep(12 * time.Second)
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
						Body: io.NopCloser(bytes.NewReader(pull)), Request: req}, nil
				case 2:
					if time.Since(start) != 12*time.Second {
						t.Fatal("second candidate did not start later")
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				default:
					t.Fatal("group made another read after the deadline")
					return nil, nil
				}
			}),
		}}
		rows, err := g.pullCICandidateCohort(t.Context(), []CITarget{first, second}, nil)
		if err != nil || len(rows) != 2 || reads != 2 || time.Since(start) != 15*time.Second {
			t.Fatalf("group exceeded the enclosing read budget: rows=%d reads=%d elapsed=%s err=%v", len(rows), reads, time.Since(start), err)
		}
		for i, row := range rows {
			var failure *Error
			if !errors.As(row.Err, &failure) || failure.Code != "provider_unavailable" ||
				row.Candidate.State == "complete" {
				t.Fatalf("member %d did not fail closed at the shared deadline: state=%s err=%v", i, row.Candidate.State, row.Err)
			}
		}
	})
}
