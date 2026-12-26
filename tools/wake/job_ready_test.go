package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type readyStatusFixture struct {
	seen   []string
	status map[string]client.JobStatus
	err    map[string]error
}

func (r *readyStatusFixture) JobStatus(_ context.Context, id string) (client.JobStatus, error) {
	r.seen = append(r.seen, id)
	return r.status[id], r.err[id]
}

func TestJobReadyRecheckUsesDistinctExactCurrentAssignedStates(t *testing.T) {
	r := readyStatusFixture{status: map[string]client.JobStatus{
		"completed": {ID: "completed", WorkerID: "worker", Status: "completed"},
		"blocked":   {ID: "blocked", WorkerID: "worker", Status: "blocked"},
		"moved":     {ID: "moved", WorkerID: "other", Status: "active"},
		"unblocked": {ID: "unblocked", WorkerID: "worker", Status: "active"},
	}, err: map[string]error{"missing": &client.Error{Status: 404, Code: "not_found"}}}
	stale := []string{"", "completed", "blocked", "moved", "completed", "missing"}
	if ready, err := recheckJobReady(t.Context(), &r, "worker", stale); ready || err != nil || !reflect.DeepEqual(r.seen, []string{"completed", "blocked", "moved", "missing"}) {
		t.Fatalf("stale ready=%t err=%v calls=%v", ready, err, r.seen)
	}
	if ready, err := recheckJobReady(t.Context(), &r, "worker", []string{"unblocked"}); !ready || err != nil {
		t.Fatalf("current unblock ready=%t err=%v", ready, err)
	}
}

func TestJobReadyRecheckPreservesUncertainWorkAlongsideConfirmedReadiness(t *testing.T) {
	busy := errors.New("fixture observation temporarily unavailable")
	r := readyStatusFixture{status: map[string]client.JobStatus{"fresh": {ID: "fresh", WorkerID: "worker", Status: "active"}}, err: map[string]error{"later": busy}}
	if ready, err := recheckJobReady(t.Context(), &r, "worker", []string{"later", "fresh"}); !ready || !errors.Is(err, busy) {
		t.Fatalf("known readiness and unknown result must be independent: ready=%t err=%v", ready, err)
	}
	r.status["later"] = client.JobStatus{ID: "later", WorkerID: "worker", Status: "active"}
	delete(r.err, "later")
	if ready, err := recheckJobReady(t.Context(), &r, "worker", []string{"later"}); !ready || err != nil {
		t.Fatalf("retry after a transient error lost readiness: ready=%t err=%v", ready, err)
	}
}
