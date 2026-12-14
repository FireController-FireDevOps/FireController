//go:build packaged_smoke

package packagedsmoke

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Operational boot bookkeeping is the only permitted difference from the
// exact retained snapshot. Validate those rows before adopting their digests.
func assertRetainedRestartStarted(t *testing.T, stopped, running upgradeState, instance string, round int) {
	t.Helper()
	const boots = "instance_boots"
	oldBoots, newBoots := stopped.restartRows[boots], running.restartRows[boots]
	if len(oldBoots) != round+1 || len(newBoots) != len(oldBoots)+1 || !slices.Equal(oldBoots, newBoots[:len(oldBoots)]) {
		t.Fatal("startup did not append exactly one boot while preserving earlier boots")
	}
	boot := decodeRestartBoot(t, newBoots[len(oldBoots)])
	if !strings.HasPrefix(boot.id, "boot_") || boot.instance != instance || boot.clean != 0 || boot.stopped != "" {
		t.Fatal("startup recorded an invalid owned boot")
	}
	if _, err := time.Parse(time.RFC3339Nano, boot.started); err != nil {
		t.Fatal("startup recorded an invalid boot time")
	}
	want := maps.Clone(stopped.metadata)
	stage := "instance_health:boot_stage:" + boot.id
	if _, exists := want[stage]; exists {
		t.Fatal("startup reused a prior boot marker")
	}
	want[stage] = "serving"
	if !maps.Equal(want, running.metadata) || running.counts["metadata"] != stopped.counts["metadata"]+1 {
		t.Fatal("startup changed metadata outside its new serving marker")
	}
	expected := adoptRestartTables(stopped, running, boots, "metadata")
	expected.metadata = want
	if runtime.GOOS == "windows" {
		// The native Windows harness kills fcd; there is no graceful process
		// interrupt. Verify the single resulting incident rather than hiding it.
		assertWindowsRestartIssue(t, stopped, running, oldBoots[len(oldBoots)-1], boot.started, round)
		expected = adoptRestartTables(expected, running, "instance_health_issues")
	}
	if !reflect.DeepEqual(expected, running) {
		t.Fatal("startup changed retained state outside verified boot telemetry")
	}
}

func assertRetainedRestartStopped(t *testing.T, running, stopped upgradeState) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if !reflect.DeepEqual(running, stopped) {
			t.Fatal("forced Windows termination changed retained state")
		}
		return
	}
	const boots = "instance_boots"
	oldBoots, newBoots := running.restartRows[boots], stopped.restartRows[boots]
	last := len(oldBoots) - 1
	if last < 0 || len(newBoots) != len(oldBoots) || !slices.Equal(oldBoots[:last], newBoots[:last]) {
		t.Fatal("shutdown changed an earlier boot")
	}
	oldBoot, newBoot := decodeRestartBoot(t, oldBoots[last]), decodeRestartBoot(t, newBoots[last])
	at, err := time.Parse(time.RFC3339Nano, newBoot.stopped)
	start, _ := time.Parse(time.RFC3339Nano, oldBoot.started)
	if err != nil || at.Before(start) || newBoot.clean != 1 {
		t.Fatal("graceful shutdown did not stop the current boot")
	}
	oldBoot.clean, oldBoot.stopped = newBoot.clean, newBoot.stopped
	if oldBoot != newBoot || !reflect.DeepEqual(adoptRestartTables(running, stopped, boots), stopped) {
		t.Fatal("shutdown changed retained state outside its clean boot marker")
	}
}

type restartBoot struct {
	id, instance, started, stopped string
	clean                          int
}

func decodeRestartBoot(t *testing.T, row string) (boot restartBoot) {
	t.Helper()
	var fields []json.RawMessage
	decode(t, []byte(row), &fields)
	if len(fields) != 5 {
		t.Fatal("unexpected boot columns")
	}
	for i, field := range []any{&boot.id, &boot.instance, &boot.started, &boot.clean, &boot.stopped} {
		decode(t, fields[i], field)
	}
	return boot
}

func assertWindowsRestartIssue(t *testing.T, stopped, running upgradeState, previous, started string, round int) {
	t.Helper()
	const issues = "instance_health_issues"
	prior, current := stopped.restartRows[issues], running.restartRows[issues]
	if len(current) != 1 || len(prior) != round {
		t.Fatal("forced restart did not maintain exactly one unclean restart issue")
	}
	var fields []json.RawMessage
	decode(t, []byte(current[0]), &fields)
	var id string
	decode(t, fields[0], &id)
	if !strings.HasPrefix(id, "health_issue_") {
		t.Fatal("forced restart issue has no identity")
	}
	first := started
	if round > 0 {
		var priorFields []json.RawMessage
		decode(t, []byte(prior[0]), &priorFields)
		if !slices.Equal(priorFields[0], fields[0]) {
			t.Fatal("forced restart replaced its existing issue")
		}
		decode(t, priorFields[5], &first)
	}
	previousBoot := decodeRestartBoot(t, previous)
	detail := fmt.Sprintf("The controller restarted without a clean shutdown following the start at %s.", previousBoot.started)
	if round > 0 {
		detail += fmt.Sprintf(" %d unclean starts in the last hour.", round+1)
	}
	want, err := json.Marshal([]any{id, "unclean_restart", "", "warning", "open", first, started,
		round + 1, detail, "", "", "", 0, "", "", "", "", "", "", "", ""}) // report_identity is empty for detector-owned issues.
	if err != nil || string(want) != current[0] {
		t.Fatal("forced restart changed data outside the expected unclean restart incident")
	}
}

func adoptRestartTables(before, after upgradeState, tables ...string) upgradeState {
	before.tables = maps.Clone(before.tables)
	before.counts = maps.Clone(before.counts)
	before.restartRows = maps.Clone(before.restartRows)
	for _, table := range tables {
		before.tables[table] = after.tables[table]
		before.counts[table] = after.counts[table]
		if rows, exists := after.restartRows[table]; exists {
			before.restartRows[table] = rows
		}
	}
	return before
}
