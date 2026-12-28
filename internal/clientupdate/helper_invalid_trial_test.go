//go:build !windows

package clientupdate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMalformedHelperTrialCannotOverwriteSettledRollback(t *testing.T) {
	for name, malformed := range map[string][]byte{
		"truncated":          []byte(`{"revision":`),
		"missing_revision":   []byte(`{"starts":1}`),
		"trailing":           []byte(`{"revision":"` + revisionB + `","starts":1} garbage`),
		"invalid_helper_key": []byte(`{"revision":"` + revisionB + `","id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","starts":1,"starts_by_helper":{"bad":1}}`),
		"invalid_helper_max": []byte(`{"revision":"` + revisionB + `","id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","starts":2,"starts_by_helper":{"` + fixtureHelperKey + `":1}}`),
	} {
		t.Run(name, func(t *testing.T) {
			i := Installation{Root: t.TempDir()}
			release := filepath.Join(i.Root, revisionC)
			for path, revision := range map[string]string{
				i.helper(): revisionB, i.previousHelper(): revisionA,
				filepath.Join(release, "bin", "fc-wake"): revisionC,
			} {
				if err := writeFile(path, []byte(newRelease(revision).programs["fc-wake"]), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := writeFile(i.helperTrialPath(), malformed, 0o600); err != nil {
				t.Fatal(err)
			}
			// Startup can report the error and continue running; it must not
			// remove the evidence that B might still be unproven.
			if restored, err := startFixtureHelper(t.Context(), i, revisionB); restored || err == nil {
				t.Fatal(restored, err)
			}
			if err := i.ConfirmHelper(t.Context(), revisionB, ""); err == nil {
				t.Fatal("confirmed malformed trial")
			}
			if _, err := i.installHelper(release, revisionC, false); err == nil {
				t.Fatal("replaced helper with uncertain trial")
			}
			if i.HelperRevision() != revisionB || binaryRevision(i.previousHelper()) != revisionA {
				t.Fatal("installed or settled rollback changed")
			}
			if data, err := os.ReadFile(i.helperTrialPath()); err != nil || !bytes.Equal(data, malformed) {
				t.Fatal("malformed trial evidence lost", err)
			}
		})
	}
}

func TestManualUpdateRepairsUncertainTrial(t *testing.T) {
	for _, tc := range []struct {
		name    string
		target  string
		unknown bool
	}{
		{"damaged journal", revisionC, false},
		{"same release", revisionB, false},
		{"unknown installed revision", revisionC, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.publish(newRelease(revisionB))
			if _, err := f.checkNow(); err != nil {
				t.Fatal(err)
			}
			if tc.unknown {
				if err := writeFile(f.helper(), []byte("unreadable revision"), 0755); err != nil {
					t.Fatal(err)
				}
			} else if err := writeFile(f.helperTrialPath(), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			f.publish(newRelease(tc.target))
			if tc.target != revisionB {
				for range maxAttempts {
					if _, err := f.checkNow(); err == nil {
						t.Fatal("automatic update replaced uncertain trial")
					}
				}
				failure := f.readState().Failure
				if failure == nil || !strings.Contains(failure.Reason, "fctl clients update") || f.issues("open") != 1 {
					t.Fatal("missing recovery advice", failure)
				}
			}
			result, err := f.Update(t.Context(), f.binding, false)
			if err != nil || result.WakeHelper != "restarting" || !f.HelperOnTrial() || f.HelperRevision() != tc.target || binaryRevision(f.previousHelper()) != revisionA {
				t.Fatal(result, err, f.HelperRevision(), binaryRevision(f.previousHelper()))
			}
			if f.readState().Failure != nil || f.issues("open") != 0 {
				t.Fatal("repair did not clear the failure")
			}
			for start := 1; start <= helperStarts+1; start++ {
				if restored, err := startFixtureHelper(t.Context(), f.Installation, tc.target); err != nil || restored != (start > helperStarts) {
					t.Fatal(start, restored, err)
				}
			}
			if f.HelperRevision() != revisionA || f.HelperOnTrial() {
				t.Fatal("lost the settled rollback")
			}
		})
	}
}

func TestManualTrialRepairKeepsFallbackAcrossInterruption(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	release := filepath.Join(i.Root, revisionC)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionC).programs["fc-wake"]), 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(i.helperTrialPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := i.installHelperTransition(t.Context(), release, revisionC, false, true, &State{}); err != nil {
		t.Fatal(err)
	}
	// Simulate a stop after publishing the repaired journal but before
	// replacing B. Another update must still see B as unproven.
	if err := writeFile(i.helper(), []byte(newRelease(revisionB).programs["fc-wake"]), 0755); err != nil {
		t.Fatal(err)
	}
	if !i.HelperOnTrial() {
		t.Fatal("interruption promoted B to the settled helper")
	}
	if _, err := i.installHelper(release, revisionC, true); err != nil || binaryRevision(i.previousHelper()) != revisionA {
		t.Fatal("lost the settled rollback", err)
	}
}

func TestManualTrialRepairNeedsUsableRollback(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	if err := writeFile(i.helperTrialPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(i.previousHelper(), []byte("damaged"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := i.installHelperTransition(t.Context(), t.TempDir(), revisionC, false, true, &State{}); err == nil || !strings.Contains(err.Error(), "docs/client-updates.md") {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(i.helperTrialPath()); err != nil || string(data) != "{" || i.HelperRevision() != revisionB {
		t.Fatal("lost the damaged journal or installed binary", err)
	}
}
