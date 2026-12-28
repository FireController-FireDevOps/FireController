//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

type observedRotationWake struct {
	fakeHostWake
	result error
	again  func()
	count  int
}

func (s *observedRotationWake) StreamHostWakeObserved(_ context.Context, _, _ string, _ func(client.HostWakeAttentionPage) error, observed func()) error {
	s.count++
	if s.count == 1 {
		for range 8 {
			observed()
			time.Sleep(15 * time.Second)
		}
		return s.result
	}
	observed()
	s.again()
	return context.Canceled
}

func TestFollowRotatesOnlyHealthyStreamDeadline(t *testing.T) {
	for _, explicitFault := range []bool{false, true} {
		name := "healthy transport deadline"
		if explicitFault {
			name = "explicit service failure"
		}
		t.Run(name, func(t *testing.T) {
			// Obtain the actual client error representation from an
			// authenticated observed stream. A shorter caller deadline
			// exercises the same read exit as its normal two-minute budget.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"instance_id":"instance-fixture"}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, ": keepalive\n\n")
				w.(http.Flusher).Flush()
				if explicitFault {
					fmt.Fprint(w, "event: error\ndata: {\"error\":{\"code\":\"deadline_exceeded\",\"message\":\"Service operation failed.\"},\"request_id\":\"fixture\"}\n\n")
					return
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			file, _, _ := startupConsumerFixture(t, server.URL, true)
			binding, configErr := profile.LoadBinding(file, "manager")
			if configErr != nil {
				t.Fatal(configErr)
			}
			fc, err := client.New(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			defer fc.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			seen := false
			result := fc.StreamHostWakeObserved(ctx, "local-host", "cursor", func(client.HostWakeAttentionPage) error {
				t.Fatal("fixture should send keepalive only")
				return nil
			}, func() { seen = true })
			if !seen {
				t.Fatal("fixture did not reach authenticated stream observation", result)
			}
			var failure *client.Error
			if explicitFault {
				if !errors.As(result, &failure) || failure.Code != "deadline_exceeded" || errors.Is(result, context.DeadlineExceeded) {
					t.Fatalf("unexpected explicit fault representation: %T %v", result, result)
				}
			} else if !errors.Is(result, context.DeadlineExceeded) || errors.As(result, &failure) {
				t.Fatalf("normal stream read deadline was not raw context deadline: %T %v", result, result)
			}

			// Exercise the complete follow/reconnect path with that exact
			// returned representation and fake time across the settle window.
			path := filepath.Join(t.TempDir(), "journal")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var connection wakeConnection
				state := wakeState{Cursor: "cursor"}
				service := &observedRotationWake{result: result, again: func() {
					live, stop, ok := connection.settlement(time.Now(), selfUpdateSettle)
					if stop != nil {
						defer stop()
					}
					if ok == explicitFault || ok && live.Err() != nil {
						t.Errorf("settlement credit after rotation: got %v, explicit fault=%v", ok, explicitFault)
					}
					cancel()
				}}
				err := followWithConnection(ctx, service, "local-host", path, &state, func(context.Context, string) error { return nil }, newWakeReconnectTimer, &connection)
				if !errors.Is(err, context.Canceled) || service.count != 2 {
					t.Fatalf("unexpected follow rotation result: %d streams, %v", service.count, err)
				}
			})
		})
	}
}
