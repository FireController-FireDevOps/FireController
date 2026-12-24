package instancehealth

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// kindsInSource lists every kind this package can report.
func kindsInSource(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`(?:\bkind: |Kind\s+= )"([a-z_]+)"`)
	var kinds []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range literal.FindAllStringSubmatch(string(source), -1) {
			kinds = append(kinds, found[1])
		}
	}
	return kinds
}

func storedKinds(t *testing.T) map[string]bool {
	t.Helper()
	var table string
	if err := phoneAlertStore(t).DB().QueryRow(`SELECT sql FROM sqlite_master WHERE name='instance_health_issues'`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(table, "kind IN (")
	list, _, _ = strings.Cut(list, ")")
	stored := map[string]bool{}
	for _, kind := range strings.Split(list, ",") {
		stored[strings.Trim(kind, "'")] = true
	}
	return stored
}

// The database refuses a kind its table does not list, and that fails the
// whole round of checks, not only the one alert.
func TestEveryReportedKindCanBeStored(t *testing.T) {
	kinds, stored := kindsInSource(t), storedKinds(t)
	if len(kinds) < 10 || len(stored) < 10 {
		t.Fatal("kinds not found", kinds, stored)
	}
	for _, kind := range kinds {
		if !stored[kind] {
			t.Error("the instance_health_issues table refuses", kind)
		}
	}
}
