package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestHistoryCaptureCommandBudgetLeavesBothPhasesAfterBootstrap(t *testing.T) {
	budget := HistoryCaptureCommandBudget()
	if budget != 30*time.Second || budget-bootstrapTimeout != historyCaptureSetupTimeout+historyCaptureBodyTimeout {
		t.Fatalf("export budget %s does not cover identity plus both capture phases", budget)
	}
}

func TestHistoryTransportBudgetKeepsDomainHeadroom(t *testing.T) {
	history := sourceWaitOptions{seconds: 2, budget: HistoryCollectionBudget}
	other := sourceWaitOptions{seconds: 2}
	if got := history.requestBudget(); got != 10*time.Second {
		t.Fatalf("history request budget = %s, want 10s", got)
	}
	if got := other.requestBudget(); got != 5*time.Second {
		t.Fatalf("other request budget = %s, want 5s", got)
	}
	history.seconds = 0
	if got := history.requestBudget(); got != 8*time.Second {
		t.Fatalf("immediate history request budget = %s, want 8s", got)
	}
}

func TestHistoryTransportBudgetReachesHTTPRead(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		wait                         int
		headerLimit, arrival, budget time.Duration
	}{
		{"short request budget", 2, requestTimeout, 8 * time.Second, 10 * time.Second},
		{"production header limit", 15, newTransport().ResponseHeaderTimeout, 12 * time.Second, 23 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
					ResponseHeaderTimeout: tc.headerLimit,
					// Proxy is an observation point on the real request, including
					// when the client clones its transport for a longer wait.
					Proxy: func(r *http.Request) (*url.URL, error) {
						calls++
						if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/history/collections/"+id || r.Header.Get("Prefer") != fmt.Sprintf("wait=%d", tc.wait) {
							t.Error("unexpected History operation request")
						}
						deadline, ok := r.Context().Deadline()
						if !ok || time.Until(deadline) != tc.budget {
							t.Errorf("HTTP request budget = %s, want %s", time.Until(deadline), tc.budget)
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
							time.Sleep(tc.arrival)
							_, _ = io.WriteString(producer, fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body))
						}()
						return consumer, nil
					},
				}
				defer transport.CloseIdleConnections()
				c.transport, c.http = transport, &http.Client{Transport: transport}
				got, err := c.HistoryCollection(t.Context(), id, tc.wait)
				if err != nil || calls != 1 || got.ID != id || got.State != "queued" {
					t.Fatalf("read result: %+v, calls=%d, error=%v", got, calls, err)
				}
			})
		})
	}
}

const historyTestMiB = 1 << 20

type pacedHistoryCaptureBody struct {
	ctx         context.Context
	body        *bytes.Reader
	leftInChunk int
}

func (r *pacedHistoryCaptureBody) Read(p []byte) (int, error) {
	if r.body.Len() == 0 {
		return 0, io.EOF
	}
	if r.leftInChunk == 0 {
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-time.After(time.Second):
		}
		r.leftInChunk = historyTestMiB
	}
	n, err := r.body.Read(p[:min(len(p), r.leftInChunk)])
	r.leftInChunk -= n
	return n, err
}

func TestHistoryCaptureCompletesAfterOrdinaryRequestBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "history_collection_0123456789abcdef0123456789abcdef"
		const page = "history_page_0123456789abcdef0123456789abcdef"
		base, err := url.Parse("https://synthetic.invalid")
		if err != nil {
			t.Fatal(err)
		}
		type ordinaryComment struct {
			ID     int
			Body   string
			Author map[string]any
		}
		comments := make([]ordinaryComment, 100)
		for i := range comments {
			comments[i] = ordinaryComment{ID: i + 1, Body: strings.Repeat("normal review discussion. ", 2450), Author: map[string]any{"ID": 7, "Login": "reviewer", "Kind": "User"}}
		}
		facts, err := json.Marshal(comments)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(HistoryCapture{
			Version: 1, RepositoryID: 42, RepositoryName: "owner/project", PullNumber: 47,
			Resource: "issue_comments", Page: 1, CollectedAt: "2026-10-17T00:00:00Z",
			Count: len(comments), Facts: facts,
		})
		if err != nil || len(body) <= 6*historyTestMiB || len(body) >= 8*historyTestMiB {
			t.Fatalf("unexpected ordinary capture size %d: %v", len(body), err)
		}
		const token = "synthetic-private-credential"
		c := &Client{
			base: base, token: token,
			identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"},
		}
		wantBudget := 20 * time.Second
		headerDelay := 4 * time.Second
		c.http = &http.Client{Timeout: requestTimeout, Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/history/collections/"+id+"/pages/"+page ||
				r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("Prefer") != "" {
				t.Error("unexpected History Capture request")
			}
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) != wantBudget {
				t.Errorf("capture request budget = %s, want %s", time.Until(deadline), wantBudget)
			}
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(headerDelay):
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(&pacedHistoryCaptureBody{ctx: r.Context(), body: bytes.NewReader(body)})}, nil
		})}
		start := time.Now()
		got, err := c.HistoryCapture(t.Context(), id, page)
		if err != nil || !bytes.Equal(got.Facts, facts) || time.Since(start) <= historyCaptureSetupTimeout {
			t.Fatalf("capture did not complete past ordinary timeout: count=%d elapsed=%s err=%v", got.Count, time.Since(start), err)
		}
		headerDelay = time.Second
		wantBudget = 9 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), wantBudget)
		defer cancel()
		if got, err := c.HistoryCapture(ctx, id, page); err != nil || !bytes.Equal(got.Facts, facts) {
			t.Fatalf("ordinary capture with an earlier caller deadline: %v", err)
		}
	})
}

type historyPhaseReader func([]byte) (int, error)

func (f historyPhaseReader) Read(p []byte) (int, error) { return f(p) }

func TestHistoryCaptureSetupAndBodyTimeoutIndependently(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		headers, body, elapsed time.Duration
		headerReturned         bool
	}{
		{"setup", 11 * time.Second, 0, 10 * time.Second, false},
		{"body", time.Second, 11 * time.Second, 11 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const id = "history_collection_0123456789abcdef0123456789abcdef"
				const page = "history_page_0123456789abcdef0123456789abcdef"
				base, err := url.Parse("https://synthetic.invalid")
				if err != nil {
					t.Fatal(err)
				}
				c := &Client{base: base, token: "synthetic-private-credential",
					identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"}}
				body, err := json.Marshal(HistoryCapture{Version: 1, RepositoryID: 42, RepositoryName: "owner/project",
					PullNumber: 47, Resource: "issue_comments", Page: 1, CollectedAt: "2026-10-17T00:00:00Z", Facts: json.RawMessage("[]")})
				if err != nil {
					t.Fatal(err)
				}
				var headersReturned, bodyRead bool
				wait := func(ctx context.Context, d time.Duration) error {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(d):
						return nil
					}
				}
				c.http = &http.Client{Timeout: requestTimeout, Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/history/collections/"+id+"/pages/"+page {
						t.Error("unexpected History capture request")
					}
					if err := wait(r.Context(), tc.headers); err != nil {
						return nil, err
					}
					headersReturned = true
					reader := bytes.NewReader(body)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(historyPhaseReader(func(p []byte) (int, error) {
							if !bodyRead {
								bodyRead = true
								if err := wait(r.Context(), tc.body); err != nil {
									return 0, err
								}
							}
							return reader.Read(p)
						}))}, nil
				})}
				start := time.Now()
				_, err = c.HistoryCapture(t.Context(), id, page)
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != "deadline_exceeded" || time.Since(start) != tc.elapsed ||
					headersReturned != tc.headerReturned || bodyRead != tc.headerReturned {
					t.Fatalf("phase outcome: %v elapsed=%s headers=%t body_read=%t", err, time.Since(start), headersReturned, bodyRead)
				}
			})
		})
	}
}

func TestHistoryEnqueueBudgetAccommodatesWriterAndFinalRead(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parent     time.Duration
		wantWait   string
		wantBudget time.Duration
	}{
		{"full wait", 0, "wait=2", 12 * time.Second},
		{"earlier caller", 11 * time.Second, "wait=1", 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const id = "history_collection_0123456789abcdef0123456789abcdef"
				const key = "ordinary-enqueue-key"
				const body = `{"id":"history_collection_0123456789abcdef0123456789abcdef","revision":1,"state":"queued"}`
				base, err := url.Parse("http://synthetic.invalid")
				if err != nil {
					t.Fatal(err)
				}
				ctx := t.Context()
				if tc.parent > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.parent)
					defer cancel()
				}
				transport := &http.Transport{
					ResponseHeaderTimeout: requestTimeout,
					Proxy: func(r *http.Request) (*url.URL, error) {
						if r.Method != http.MethodPost || r.Header.Get("Prefer") != tc.wantWait || r.Header.Get("Idempotency-Key") != key {
							t.Error("unexpected History enqueue wait or receipt key")
						}
						deadline, ok := r.Context().Deadline()
						if !ok || time.Until(deadline) != tc.wantBudget {
							t.Errorf("enqueue request budget = %s, want %s", time.Until(deadline), tc.wantBudget)
						}
						return nil, nil
					},
					DialContext: func(context.Context, string, string) (net.Conn, error) {
						consumer, producer := net.Pipe()
						go func() {
							defer producer.Close()
							r, err := http.ReadRequest(bufio.NewReader(producer))
							if err != nil {
								t.Errorf("read synthetic enqueue request: %v", err)
								return
							}
							_, _ = io.Copy(io.Discard, r.Body)
							_ = r.Body.Close()
							time.Sleep(8 * time.Second)
							_, _ = io.WriteString(producer, fmt.Sprintf("HTTP/1.1 202 Accepted\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body))
						}()
						return consumer, nil
					},
				}
				defer transport.CloseIdleConnections()
				c := &Client{base: base, token: "synthetic-private-credential",
					identity:  profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"},
					transport: transport, http: &http.Client{Transport: transport}}
				got, err := c.CollectHistory(ctx, key, HistorySelection{PullNumbers: []int64{47}}, 2)
				if err != nil || got.Receipt == nil || got.Receipt.ID != id || got.Operation != nil {
					t.Fatalf("enqueue result: %+v, error=%v", got, err)
				}
			})
		})
	}
}

func TestHistoryShortWaitKeepsExistingTransportConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "history_collection_0123456789abcdef0123456789abcdef"
		base := &url.URL{Scheme: "http", Host: "synthetic.invalid"}
		body, err := json.Marshal(HistoryCollection{
			ID: id, ProjectID: "project-one", RepositoryID: 42, State: "queued", Revision: 1,
			Selection: HistorySelection{PullNumbers: []int64{47}},
			Position:  HistoryPosition{Resource: "pull", Page: 1}, PassNumber: 1,
			CreatedAt: "2026-10-17T00:00:00Z", UpdatedAt: "2026-10-17T00:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		dials := 0
		transport := &http.Transport{
			ResponseHeaderTimeout: newTransport().ResponseHeaderTimeout,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				dials++
				conn, peer := net.Pipe()
				go func() {
					defer peer.Close()
					reader := bufio.NewReader(peer)
					for range 2 {
						req, err := http.ReadRequest(reader)
						if err != nil {
							return
						}
						req.Body.Close()
						if _, err := fmt.Fprintf(peer, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
							return
						}
					}
				}()
				return conn, nil
			},
		}
		defer transport.CloseIdleConnections()
		c := &Client{base: base, token: "synthetic-local-only", transport: transport, http: &http.Client{Transport: transport, Timeout: requestTimeout},
			identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"}}
		for _, wait := range []int{0, 2} {
			got, err := c.HistoryCollection(t.Context(), id, wait)
			if err != nil || got.ID != id {
				t.Fatalf("History read with wait=%d failed: %v", wait, err)
			}
		}
		if dials != 1 {
			t.Fatalf("bounded short wait opened %d connections, want 1", dials)
		}
	})
}

type countedHistoryReadBody struct {
	consumed int
	left     int
}

func (b *countedHistoryReadBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.left)
	for i := range p[:n] {
		p[i] = ' '
	}
	b.left -= n
	b.consumed += n
	return n, nil
}

func (*countedHistoryReadBody) Close() error { return nil }

func TestOrdinaryHistoryCollectionStopsAtResponseLimit(t *testing.T) {
	const id = "history_collection_0123456789abcdef0123456789abcdef"
	const limit = 4 << 20
	body := &countedHistoryReadBody{left: limit + 64}
	c := &Client{
		base:     &url.URL{Scheme: "https", Host: "synthetic.invalid"},
		identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"},
		http: &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body, Request: r}, nil
		})},
	}
	_, err := c.HistoryCollection(t.Context(), id, 0)
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "invalid_response" || body.consumed != limit+1 {
		t.Fatalf("ordinary History read consumed %d bytes, want %d: %v", body.consumed, limit+1, err)
	}
}
