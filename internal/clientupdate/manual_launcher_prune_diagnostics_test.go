//go:build linux || darwin

package clientupdate

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualPruneReportsLauncherCensusAndFailsClosed(t *testing.T) {
	for _, problem := range []string{"absent", "non-directory", "unresolved"} {
		t.Run(problem, func(t *testing.T) {
			i := pruningFixture(t, keepReleases+2)
			bin := filepath.Join(i.Home, ".local", "bin")
			config := filepath.Join(i.Home, ".config", "firecontroller")
			if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
				t.Fatal(err)
			}
			switch problem {
			case "non-directory":
				if err := os.WriteFile(config, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unresolved":
				if err := os.Symlink(filepath.Join(i.Home, "missing"), config); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(previous)
			removed, err := i.prune(t.Context())
			message := output.String()
			if !strings.Contains(message, bin) || !strings.Contains(message, config) ||
				!strings.Contains(message, "custom launcher folders are not available") || !strings.Contains(message, "before pruning") {
				t.Fatal("manual prune did not state exact census scope", message)
			}
			oldest := filepath.Join(i.Root, fmt.Sprintf("%040d", 0))
			if problem == "absent" {
				if err != nil || removed != 2 {
					t.Fatal("absent declared folders must not block normal manual pruning", removed, err)
				}
				if _, err := os.Stat(oldest); !os.IsNotExist(err) {
					t.Fatal("expected eligible release removed", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), config) || removed != 0 {
					t.Fatal("incomplete known folder census did not prevent deletion", removed, err)
				}
				for n := range keepReleases + 2 {
					if _, err := os.Stat(filepath.Join(i.Root, fmt.Sprintf("%040d", n))); err != nil {
						t.Fatal("release deleted after incomplete inspection", n, err)
					}
				}
			}
		})
	}
}
