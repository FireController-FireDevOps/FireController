//go:build !windows

package clientupdate

import (
	"bytes"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func (f *fixture) openUpdateFailure(t *testing.T) reportTarget {
	t.Helper()
	f.publish(newRelease(revisionB))
	state := f.readState()
	state.Failure = &Failure{Revision: revisionB, Attempts: maxAttempts, Reason: "fixture failure"}
	if err := f.writeState(state); err != nil {
		t.Fatal(err)
	}
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	failure := f.readState().Failure
	if failure == nil || !failure.Reported || failure.ReportTarget == nil || f.issues("open") != 1 {
		t.Fatal("failure was not reported to the original service", failure)
	}
	// The retained file contains no credential or token, even though the
	// original authenticated report can be recovered after a profile switch.
	bound, profileErr := profile.LoadBinding(f.binding.ProfilesFile, f.binding.Profile)
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	credential, err := os.ReadFile(bound.CredentialFile)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.statePath())
	if err != nil || len(bytes.TrimSpace(credential)) == 0 ||
		bytes.Contains(data, bytes.TrimSpace(credential)) || bytes.Contains(data, []byte(bound.CredentialFile)) {
		t.Fatal("update bookkeeping retained a credential", err)
	}
	return *failure.ReportTarget
}

func TestHealthReportResolvesOriginalServiceAfterProfileSwitch(t *testing.T) {
	a, b := setup(t), setup(t)
	target := a.openUpdateFailure(t)
	b.publish(newRelease(revisionC))
	if err := a.SetAutoUpdate(&b.binding); err != nil {
		t.Fatal(err)
	}
	if result, err := a.checkNow(); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	if a.issues("open") != 0 || a.issues("resolved") != 1 ||
		b.issues("open") != 0 || b.issues("resolved") != 0 || a.readState().Failure != nil {
		t.Fatal("the original report was not resolved", target.Identity)
	}
}

func TestHealthReportResolvesOriginalWhileFollowedServiceUnavailable(t *testing.T) {
	for _, mode := range []string{"unreachable", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			a, b := setup(t), setup(t)
			a.openUpdateFailure(t)
			// A manual install remedies the failed revision but leaves the
			// original report pending until an authenticated resolution.
			if _, err := a.Install(t.Context(), a.local(newRelease(revisionB)), false); err != nil {
				t.Fatal(err)
			}
			pending := a.readState().Failure
			if pending == nil || !pending.Reported || pending.Attempts != 0 || pending.ReportTarget == nil {
				t.Fatal("manual recovery did not retain original report", pending)
			}
			if err := a.SetAutoUpdate(&b.binding); err != nil {
				t.Fatal(err)
			}
			if mode == "unreachable" {
				b.service.Close()
			} else if err := os.Remove(b.binding.ProfilesFile); err != nil {
				t.Fatal(err)
			}
			if _, err := a.checkNow(); err == nil {
				t.Fatal("expected followed service failure")
			}
			if a.issues("open") != 0 || a.issues("resolved") != 1 || a.readState().Failure != nil ||
				b.issues("open") != 0 || b.issues("resolved") != 0 {
				t.Fatal("unavailable followed service blocked original resolution")
			}
		})
	}
}

func TestHealthReportUnavailableFollowedServiceCannotCreateTarget(t *testing.T) {
	f := setup(t)
	state := f.readState()
	state.Failure = &Failure{Revision: revisionB, Attempts: maxAttempts, Reason: "fixture failure"}
	if err := f.writeState(state); err != nil {
		t.Fatal(err)
	}
	f.service.Close()
	if _, err := f.checkNow(); err == nil {
		t.Fatal("expected followed service failure")
	}
	retained := f.readState().Failure
	if retained == nil || retained.ReportTarget != nil || retained.Reported || retained.Attempts != maxAttempts {
		t.Fatal("unavailable followed service changed unreported failure", retained)
	}
}

func TestHealthReportRetainsUnreachableOrReboundOriginalAndLegacy(t *testing.T) {
	for _, mode := range []string{"deleted", "rebound", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			a, b := setup(t), setup(t)
			target := a.openUpdateFailure(t)
			original, err := os.ReadFile(a.binding.ProfilesFile)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "deleted":
				if err := os.Remove(a.binding.ProfilesFile); err != nil {
					t.Fatal(err)
				}
			case "rebound":
				replacement, err := os.ReadFile(b.binding.ProfilesFile)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(a.binding.ProfilesFile, replacement, 0o600); err != nil {
					t.Fatal(err)
				}
			case "legacy":
				state := a.readState()
				state.Failure.ReportTarget = nil
				if err := a.writeState(state); err != nil {
					t.Fatal(err)
				}
			}
			b.publish(newRelease(revisionC))
			if err := a.SetAutoUpdate(&b.binding); err != nil {
				t.Fatal(err)
			}
			if result, err := a.checkNow(); err != nil || result.State != "updated" {
				t.Fatal(result, err)
			}
			pending := a.readState().Failure
			if pending == nil || !pending.Reported || pending.Attempts != 0 || a.issues("open") != 1 ||
				b.issues("open") != 0 || b.issues("resolved") != 0 {
				t.Fatal("original report was lost or changed", pending)
			}
			if mode == "legacy" {
				if pending.ReportTarget != nil {
					t.Fatal("legacy report invented a destination")
				}
				return
			}
			if pending.ReportTarget == nil || *pending.ReportTarget != target {
				t.Fatal("pending report lost its exact destination", pending)
			}
			if err := os.WriteFile(a.binding.ProfilesFile, original, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.checkNow(); err != nil || a.readState().Failure != nil || a.issues("resolved") != 1 {
				t.Fatal("restored original profile did not settle the report", err)
			}
		})
	}
}

func TestHealthReportExpectedIdentityRefusesBeforeMutation(t *testing.T) {
	f := setup(t)
	target := f.openUpdateFailure(t)
	// Observe mutations only after the fixture has opened its real report.
	// A no-op resolution for an unrelated reference would leave issue counts
	// unchanged, so count the wire requests independently.
	var puts atomic.Int64
	prior := f.handler.Load()
	observed := http.NewServeMux()
	observed.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
		}
		prior.ServeHTTP(w, r)
	})
	f.handler.Store(observed)
	bound, profileErr := profile.LoadBinding(f.binding.ProfilesFile, f.binding.Profile)
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	service, err := client.New(t.Context(), bound)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	// A selected project/worker that resolves to another report identity
	// must not perform even a no-op resolution against that destination.
	reference := "machine_" + strings.Repeat("1", 32)
	_, err = service.ReportHealthIssueForIdentity(t.Context(), "fixture-report-mismatch", "", "controller_fault", "resolved", "", reference, target.Identity)
	failure, ok := err.(*client.Error)
	if !ok || failure.Code != "health_report_target_changed" || f.issues("open") != 1 || f.issues("resolved") != 0 {
		t.Fatal("mismatched retained identity was not refused", err)
	}
	if got := puts.Load(); got != 0 {
		t.Fatalf("mismatched retained identity sent %d PUT requests", got)
	}
}
