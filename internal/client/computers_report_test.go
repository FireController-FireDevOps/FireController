package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func reportFixture() computers.Report {
	return computers.Report{Host: "devhost", Reading: computers.Reading{
		Name: "desk", MemoryTotalMB: 8192, MemoryFreeMB: 4096, DiskTotalMB: 10000, DiskFreeMB: 5000,
		Users: []computers.User{}, Groups: []computers.Group{},
	}, Answers: []computers.Answer{}}
}

func TestComputerReportCancellationAfterDispatchKeepsUncertainty(t *testing.T) {
	received := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/instance") {
			handshake(w)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Idempotency-Key") != "" {
			t.Error("report no longer uses the repeatable unkeyed POST")
		}
		var parsed computers.Report
		if err := json.NewDecoder(r.Body).Decode(&parsed); err != nil || !parsed.Valid() {
			t.Error("report was not accepted by fixture", err)
		}
		// The reading would already have been applied; lose the reply.
		close(received)
		<-r.Context().Done()
	}))
	defer server.Close()
	c := newClient(t, server)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.ReportComputer(ctx, reportFixture())
		done <- err
	}()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("report not received")
	}
	cancel()
	select {
	case err := <-done:
		var failure *client.Error
		if !errors.As(err, &failure) || failure.Code != "canceled" || !failure.OutcomeUnknown ||
			!strings.Contains(failure.Message, "may have been applied") || !strings.Contains(failure.Action, "repeated reports are safe") {
			t.Fatal("lost report uncertainty", err, failure)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not complete")
	}
}

func TestComputerReportPreservesPreDispatchRefusalAndEmptyOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		preCancel bool
		status    int
		nullAsks  bool
		code      string
		unknown   bool
	}{
		{name: "pre-dispatch", preCancel: true, code: "canceled"},
		{name: "service-refusal", status: http.StatusConflict, code: "computer_limit"},
		{name: "empty-order", status: http.StatusOK},
		{name: "null-asks", status: http.StatusOK, nullAsks: true, code: "invalid_response", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/instance") {
					handshake(w)
					return
				}
				if tc.preCancel {
					t.Error("pre-canceled report reached the service")
				}
				if tc.status == http.StatusConflict {
					core.WriteError(w, core.Fail("computer_limit", "Too many computers.", http.StatusConflict))
					return
				}
				if tc.nullAsks {
					write(w, http.StatusOK, map[string]any{"state": computers.OK, "asks": nil})
					return
				}
				write(w, http.StatusOK, computers.Order{State: computers.OK, Asks: []computers.Ask{}})
			}))
			defer server.Close()
			c := newClient(t, server)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.preCancel {
				cancel()
			}
			order, err := c.ReportComputer(ctx, reportFixture())
			if tc.code == "" {
				if err != nil || !order.Valid() || len(order.Asks) != 0 {
					t.Fatal(order, err)
				}
				return
			}
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.OutcomeUnknown != tc.unknown ||
				strings.Contains(failure.Action, "no mutation was requested") {
				t.Fatal("wrong report diagnostic", err, failure)
			}
		})
	}
}
