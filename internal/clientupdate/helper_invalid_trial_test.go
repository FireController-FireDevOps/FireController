//go:build !windows

package clientupdate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestMalformedHelperTrialCannotOverwriteSettledRollback(t *testing.T) {
	for name, malformed := range map[string][]byte{
		"truncated":        []byte(`{"revision":`),
		"missing_revision": []byte(`{"starts":1}`),
		"trailing":         []byte(`{"revision":"` + revisionB + `","starts":1} garbage`),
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
			if restored, err := i.StartHelper(t.Context(), revisionB); restored || err == nil {
				t.Fatal(restored, err)
			}
			if err := i.ConfirmHelper(t.Context(), revisionB); err == nil {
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
