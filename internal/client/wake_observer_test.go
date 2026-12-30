package client_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

type wakeTrace struct {
	live     context.Context
	observed int
	endings  []bool
}

func (w *wakeTrace) WakeObserved(ctx context.Context) { w.live = ctx; w.observed++ }
func (w *wakeTrace) WakeDisconnected(planned bool)    { w.endings = append(w.endings, planned) }

func TestWakeObservationEndsWithTransport(t *testing.T) {
	for _, host := range []bool{true, false} {
		for _, valid := range []bool{true, false} {
			t.Run(fmt.Sprintf("host=%v/valid=%v", host, valid), func(t *testing.T) {
				first := waitFrame(waitPage("ready"))
				last := waitFrame(waitPage("next", waitEvent(8, "message.sent")))
				if host {
					first = "event: host-wake\nid: ready\ndata: {\"items\":[],\"next_cursor\":\"ready\",\"has_more\":false}\n\n"
					last = "event: host-wake\nid: next\ndata: {\"items\":[{\"worker_id\":\"worker-one\",\"kind\":\"codex\",\"target\":\"chat\",\"claim_generation\":1,\"sequence\":3,\"event_type\":\"worker.resumed\"}],\"next_cursor\":\"next\",\"has_more\":false}\n\n"
				}
				want := 3
				if !valid {
					last = "event: unexpected\nid: next\ndata: {}\n\n"
					want = 2
				}
				s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, ": keepalive\n\n", first, ": keepalive\n\n", last)
				})
				var trace wakeTrace
				c := newClient(t, s).WithWakeStreamObserver(&trace)
				var err error
				if host {
					_, err = c.WaitForHostWake(t.Context(), "host-one", "start", 1, 1)
				} else {
					_, err = c.WaitForWakeEvents(t.Context(), "start", 1, 1)
				}
				if (err == nil) != valid || trace.observed != want || len(trace.endings) != 1 || trace.endings[0] != valid || trace.live.Err() == nil {
					t.Fatalf("trace=%+v err=%v", trace, err)
				}
			})
		}
	}
}

// A normal quiet wait rolls over to a new stream. A deadline returned
// by the service must invalidate the trial even after a valid page.
func TestFollowRotatesOnlyHealthyStreamDeadline(t *testing.T) {
	for _, quiet := range []bool{true, false} {
		s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, waitFrame(waitPage("ready")))
			if !quiet {
				fmt.Fprint(w, "event: error\ndata: {\"error\":{\"code\":\"deadline_exceeded\",\"message\":\"Try again.\"},\"request_id\":\"request-one\"}\n\n")
				return
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		var trace wakeTrace
		c := newClient(t, s).WithWakeStreamObserver(&trace)
		page, err := c.WaitForWakeEvents(t.Context(), "start", 1, 1)
		if (err == nil) != quiet || page.TimedOut != quiet || trace.observed != 1 || len(trace.endings) != 1 || trace.endings[0] != quiet || trace.live.Err() == nil {
			t.Fatalf("quiet=%v trace=%+v err=%v", quiet, trace, err)
		}
	}
}
