package instancehealth

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	alertHealthKind = regexp.MustCompile(`(?:\bkind:\s*|[kK]ind\s*=\s*)"([a-z_]+)"`)
	alertFaultClass = regexp.MustCompile(`(?:ObserveControllerFault|reportRecordFault)\([^\n]*?"([a-z_]+)/`)
	alertProducer   = regexp.MustCompile(`\bPublish(?:ControllerMessage|ControllerMessageOnce|ControllerAttention|ControllerInboxMessage|BranchNotice|FollowerNotice)\(`)
	alertMessageKey = regexp.MustCompile(`"((?:coordinator:)?[a-z]+(?:-[a-z]+)*):(?:%|")`)
	alertCode       = regexp.MustCompile("`([^`]+)`")
)

// Text shaped like a message key that is not one: the "job:" and "role:"
// message addresses, and the request keys of automatic queue changes.
var alertNotKeys = map[string]bool{"job": true, "role": true, "auto-enroll": true, "auto-enroll-closed": true}

// Shared delivery helpers that take their key from the caller.
var alertHelpers = map[string]bool{
	"internal/inbox/attention.go":               true,
	"internal/inbox/controller.go":              true,
	"internal/core/controller_inbox_message.go": true,
}

// TestAlertRegister keeps docs/alerts.md listing exactly the alerts the code
// can send. A new alert needs a row that says who gets it and why.
func TestAlertRegister(t *testing.T) {
	sent := map[string]string{}
	for kind := range ReportedKinds {
		sent[kind] = "ReportedKinds"
	}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source := string(raw)
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			add := func(pattern *regexp.Regexp) int {
				found := pattern.FindAllStringSubmatch(source, -1)
				for _, match := range found {
					if !alertNotKeys[match[1]] {
						sent[match[1]] = name
					}
				}
				return len(found)
			}
			if strings.HasPrefix(name, "internal/instancehealth/") {
				add(alertHealthKind)
			}
			add(alertFaultClass)
			if alertProducer.MatchString(source) && !alertHelpers[name] && add(alertMessageKey) == 0 {
				t.Errorf("%s sends an inbox notice, but its key has no literal \"name:\" prefix to list in docs/alerts.md", name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	page, err := os.ReadFile(filepath.Join(root, "docs", "alerts.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, found := strings.Cut(string(page), "\n## The alerts\n")
	if !found {
		t.Fatal("docs/alerts.md has no \"The alerts\" section")
	}
	table, _, _ = strings.Cut(table, "\n## ")
	listed := map[string]bool{}
	for line := range strings.Lines(table) {
		if cells := strings.Split(line, "|"); len(cells) > 2 {
			for _, code := range alertCode.FindAllStringSubmatch(cells[1], -1) {
				listed[code[1]] = true
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(sent)) {
		if !listed[kind] {
			t.Errorf("%s sends %q, which docs/alerts.md does not list: add a row saying who gets it and why", sent[kind], kind)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(listed)) {
		if sent[kind] == "" {
			t.Errorf("docs/alerts.md lists %q, which the code no longer sends", kind)
		}
	}
}
