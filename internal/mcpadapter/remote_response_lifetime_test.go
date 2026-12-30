package mcpadapter

import (
	"net/http/httptest"
	"testing"
	"time"
)

type deadlineRecordingResponse struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecordingResponse) SetWriteDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	return nil
}

func TestResponseWritesStayWithinRemoteLifetime(t *testing.T) {
	out := &deadlineRecordingResponse{ResponseRecorder: httptest.NewRecorder()}
	end := time.Now().Add(time.Second)
	scoped := privateRemoteResponse{out, end}
	if err := scoped.FlushError(); err != nil {
		t.Fatal(err)
	}
	if len(out.deadlines) != 1 || !out.deadlines[0].Equal(end) {
		t.Fatal("flush outlives request", out.deadlines)
	}
}
