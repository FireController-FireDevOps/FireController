//go:build !windows

package clientupdate

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestHealthReportLostOpenReplyReplaysExactRequest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recovered bool
	}{{"still-failed", false}, {"recovered", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.publish(newRelease(revisionB))
			state := f.readState()
			state.Failure = &Failure{Revision: revisionB, Attempts: maxAttempts, Reason: "original failure detail"}
			if err := f.writeState(state); err != nil {
				t.Fatal(err)
			}
			type observed struct{ key, body string }
			seen := make(chan observed, 4)
			ready := f.handler.Load()
			observedMux := http.NewServeMux()
			observedMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/health-issues/controller_fault") {
					ready.ServeHTTP(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				seen <- observed{r.Header.Get("Idempotency-Key"), string(body)}
				if len(seen) == 1 {
					// Commit the real first open, then lose its acknowledgement.
					recorder := httptest.NewRecorder()
					ready.ServeHTTP(recorder, r)
					if recorder.Code != http.StatusOK {
						t.Errorf("first open did not commit: %d", recorder.Code)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				ready.ServeHTTP(w, r)
			})
			f.handler.Store(observedMux)
			bound, profileErr := profile.LoadBinding(f.binding.ProfilesFile, f.binding.Profile)
			if profileErr != nil {
				t.Fatal(profileErr)
			}
			service, err := client.New(t.Context(), bound)
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			f.report(t.Context(), service, f.binding)
			pending := f.readState().Failure
			if pending == nil || pending.Reported || pending.ReportTarget == nil ||
				pending.ReportTarget.OpenKey == "" || !strings.Contains(pending.ReportTarget.OpenDetail, "original failure detail") ||
				f.issues("open") != 1 || len(seen) != 1 {
				t.Fatal("uncertain open was not retained", pending)
			}
			// Leave the first request in seen until the replay is observed.
			latest := f.readState()
			if tc.recovered {
				latest.clearFailure()
			} else {
				latest.Failure.Revision, latest.Failure.Reason = revisionC, "new local failure detail"
			}
			if err := f.writeState(latest); err != nil {
				t.Fatal(err)
			}
			f.report(t.Context(), service, f.binding)
			wantRequests := 2
			if tc.recovered {
				wantRequests = 3
			}
			if len(seen) != wantRequests {
				t.Fatal("wrong report request count", len(seen))
			}
			first, replay := <-seen, <-seen
			if first.key != pending.ReportTarget.OpenKey || first != replay {
				t.Fatal("lost reply did not replay exact key and body")
			}
			var count int
			if err := f.store.DB().QueryRow("SELECT occurrences FROM instance_health_issues WHERE kind='controller_fault'").Scan(&count); err != nil || count != 1 {
				t.Fatal("retry counted another occurrence", count, err)
			}
			if tc.recovered {
				resolution := <-seen
				if resolution.key == first.key || !strings.Contains(resolution.body, `"state":"resolved"`) || f.issues("resolved") != 1 || f.readState().Failure != nil {
					t.Fatal("recovery did not resolve the original confirmed open")
				}
			} else {
				final := f.readState().Failure
				if final == nil || !final.Reported || final.ReportTarget == nil || final.ReportTarget.OpenKey != "" ||
					final.ReportTarget.OpenDetail != "" || final.Revision != revisionC || f.issues("open") != 1 {
					t.Fatal("acknowledged report or newer failure lost", final)
				}
			}
		})
	}
}
