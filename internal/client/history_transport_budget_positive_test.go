package client

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/benhook1013/FireController/internal/profile"
)

func TestHistoryTransportBudgetKeepsDomainHeadroom(t *testing.T) {
	history := sourceWaitOptions{seconds: 2, budget: HistoryCollectionBudget}
	other := sourceWaitOptions{seconds: 2}
	if got := history.requestBudget(); got != 7*time.Second {
		t.Fatalf("history request budget = %s, want 7s", got)
	}
	if got := other.requestBudget(); got != 5*time.Second {
		t.Fatalf("other request budget = %s, want 5s", got)
	}
	history.seconds = 0
	if got := history.requestBudget(); got != 5*time.Second {
		t.Fatalf("immediate history request budget = %s, want 5s", got)
	}
}

func TestHistoryTransportBudgetReachesHTTPRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "history_collection_0123456789abcdef0123456789abcdef"
		base, err := url.Parse("http://synthetic.invalid")
		if err != nil {
			t.Fatal(err)
		}
		c := &Client{
			base:     base,
			token:    "synthetic-private-credential",
			identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"},
		}
		body, err := json.Marshal(HistoryCollection{
			ID: id, ProjectID: "project-one", RepositoryID: 42, State: "queued", Revision: 1,
			Selection: HistorySelection{PullNumbers: []int64{47}},
			Position:  HistoryPosition{Resource: "pull", Page: 1}, PassNumber: 1,
			CreatedAt: "2026-10-17T00:00:00Z", UpdatedAt: "2026-10-17T00:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		transport := &http.Transport{
			// Proxy is an observation point on the real request, including
			// when the client clones its transport for a longer wait.
			Proxy: func(r *http.Request) (*url.URL, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/history/collections/"+id || r.Header.Get("Prefer") != "wait=2" {
					t.Error("unexpected History operation request")
				}
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) != 7*time.Second {
					t.Errorf("HTTP request budget = %s, want 7s", time.Until(deadline))
				}
				return nil, nil
			},
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				consumer, producer := net.Pipe()
				go func() {
					defer producer.Close()
					request, err := http.ReadRequest(bufio.NewReader(producer))
					if err != nil {
						t.Errorf("read synthetic History request: %v", err)
						return
					}
					defer request.Body.Close()
					_, _ = io.WriteString(producer, fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body))
				}()
				return consumer, nil
			},
		}
		defer transport.CloseIdleConnections()
		c.transport, c.http = transport, &http.Client{Transport: transport}
		got, err := c.HistoryCollection(t.Context(), id, 2)
		if err != nil || calls != 1 || got.ID != id || got.State != "queued" {
			t.Fatalf("read result: %+v, calls=%d, error=%v", got, calls, err)
		}
	})
}
