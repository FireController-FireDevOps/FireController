//go:build !windows

package clientupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHelperFailedRenameReusesRollbackGeneration(t *testing.T) {
	i := failedHelperTrial(t)
	// A pending report must survive repeated failed rename and a retry.
	state := i.readState()
	target := &reportTarget{
		Binding:    Binding{ProfilesFile: "fixture-profile", Profile: "fixture"},
		InstanceID: "fixture-instance", WorkerID: "fixture-worker",
		Identity: "fixture-identity", Reference: "machine_" + strings.Repeat("7", 32),
		ResolutionKey: "fixture-resolution",
	}
	state.Failure = &Failure{Reported: true, ReportTarget: target}
	if err := i.writeState(state); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if restored, err := startFixtureHelperWithRename(t.Context(), i, revisionB, func(_, _ string) error {
			return os.ErrPermission
		}); restored || !errors.Is(err, os.ErrPermission) {
			t.Fatal(restored, err)
		}
		got := i.readState()
		if got.Rollbacks != 1 || got.LastRollbackTrial == "" || got.Failure == nil ||
			got.Failure.Revision != revisionB || got.Failure.Attempts != maxAttempts ||
			!got.Failure.Reported || got.Failure.ReportTarget == nil || *got.Failure.ReportTarget != *target ||
			i.HelperRevision() != revisionB {
			t.Fatal("retry changed or lost the exact failed trial", got, got.Failure)
		}
	}
	if restored, err := startFixtureHelper(t.Context(), i, revisionB); err != nil || !restored || i.HelperRevision() != revisionA {
		t.Fatal(restored, err, i.HelperRevision())
	}
	if got := i.readState(); got.Rollbacks != 1 {
		t.Fatal("successful retry duplicated failure generation", got.Rollbacks)
	}
	// A new trial of the same revision must be a different generation.
	release := t.TempDir()
	if err := os.MkdirAll(filepath.Join(release, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionB).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if installed, err := i.installHelper(release, revisionB, false); err != nil || !installed {
		t.Fatal(installed, err)
	}
	for start := 1; start <= helperStarts+1; start++ {
		restored, err := startFixtureHelper(t.Context(), i, revisionB)
		if err != nil || restored != (start > helperStarts) {
			t.Fatal(start, restored, err)
		}
	}
	if got := i.readState(); got.Rollbacks != 2 || got.Failure == nil ||
		got.Failure.ReportTarget == nil || *got.Failure.ReportTarget != *target {
		t.Fatal("new same-revision trial did not retain distinct generation and report", got, got.Failure)
	}
}

func TestHealthReportLongUTF8ReasonStillReportsAndKeepsLocalReason(t *testing.T) {
	f := setup(t)
	f.publish(newRelease(revisionB))
	reason := strings.Repeat("長い失敗🛑", 400)
	state := f.readState()
	state.Failure = &Failure{Revision: revisionB, Attempts: maxAttempts, Reason: reason}
	if err := f.writeState(state); err != nil {
		t.Fatal(err)
	}
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	failure := f.readState().Failure
	if failure == nil || !failure.Reported || failure.Reason != reason || f.issues("open") != 1 {
		t.Fatal("long reason did not report or local evidence was lost", failure)
	}
	var detail string
	if err := f.store.DB().QueryRow(
		"SELECT detail FROM instance_health_issues WHERE kind='controller_fault' AND state='open'").Scan(&detail); err != nil {
		t.Fatal(err)
	}
	// The service independently redacts and shortens stored detail, so
	// assert its accepted record rather than requiring the wire suffix here.
	if len(detail) > 2000 || !utf8.ValidString(detail) || !strings.Contains(detail, "Client update to") ||
		!strings.Contains(detail, "長い失敗") {
		t.Fatal("health detail not bounded at a valid UTF-8 boundary", len(detail), detail)
	}
	for _, input := range []string{"short", strings.Repeat("x", 2000), strings.Repeat("é", 1001), "bad\xffutf8"} {
		got := boundedHealthReportDetail(input)
		if !utf8.ValidString(got) || len(got) > 2000 || len(input) > 2000 && !strings.HasSuffix(got, "…") {
			t.Fatal("invalid bounded detail")
		}
		if utf8.ValidString(input) && len(input) <= 2000 && got != input {
			t.Fatal("short valid detail unexpectedly changed")
		}
	}
}
