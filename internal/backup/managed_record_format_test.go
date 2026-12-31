package backup

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// managedRecordFormat is the last-backup record as released since batch 48.
// Every release refuses a record that it would write differently, so a change
// here stops the next release from starting on live data, and the one before
// it from starting again after a rollback.
const managedRecordFormat = `{"configuration":%s,"status":{"state":"scheduled","destination":%s,"interval":"1m0s","timeout":%s,"keep":1,"next_attempt_at":"2026-12-31T14:50:51.6Z",` +
	`"last_attempt":{"started_at":"2026-12-31T13:44:58Z","finished_at":"2026-12-31T13:50:51.6Z","state":"complete","reason":"","source_instance_id":%[4]s},` +
	`"last_success":{"id":"backup_dbf0ea88fc3296f042c0b60c158b7469","state":"complete","source_instance_id":%[4]s,"path":%[5]s,"snapshot_started_at":"2026-12-31T13:44:58Z","snapshot_finished_at":"2026-12-31T13:45:30Z","event_sequence":7,"database_bytes":4096,"artifact_count":0,"artifact_bytes":0},` +
	`"retention":{"attempted_at":"2026-12-31T13:50:51.6Z","state":"complete","reason":""}},"source_instance_id":%[4]s}`

func TestManagerStartsOnTheRecordAnEarlierReleaseWrote(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	quoted := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	c := m.config
	body := fmt.Sprintf(managedRecordFormat, quoted(c), quoted(c.Destination), quoted(c.Timeout.String()), quoted(f.store.InstanceID()), quoted(c.Destination+string(os.PathSeparator)+"backup_dbf0ea88fc3296f042c0b60c158b7469"))
	if _, err := f.store.DB().Exec(`UPDATE managed_backup_state SET body_json=? WHERE singleton=1`, body); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(f.store, f.dir, c); err != nil {
		t.Fatal("refused an earlier release's record", err)
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil || status.LastSuccess == nil || status.LastSuccess.ID != "backup_dbf0ea88fc3296f042c0b60c158b7469" {
		t.Fatal("lost the earlier release's last backup", status, err)
	}
}

func TestManagedRecordKeepsTheFormatEarlierReleasesAccept(t *testing.T) {
	want := []string{"artifact_bytes", "artifact_count", "database_bytes", "event_sequence", "id", "path", "snapshot_finished_at", "snapshot_started_at", "source_instance_id", "state"}
	check := func(t *testing.T, f *restoreFixture) {
		t.Helper()
		var body string
		if err := f.store.DB().QueryRow(`SELECT body_json FROM managed_backup_state`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		var r struct {
			Status struct {
				LastSuccess map[string]json.RawMessage `json:"last_success"`
			} `json:"status"`
		}
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for key := range r.Status.LastSuccess {
			got = append(got, key)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Fatal("an earlier release would refuse this record", strings.Join(got, " "))
		}
	}
	f, m := newManagedFixture(t, 1)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	check(t, f)
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	// The backup itself still says which release wrote it.
	inspected, err := Inspect(t.Context(), status.LastSuccess.Path)
	if err != nil || inspected.WrittenBy == "" || inspected.DatabaseLayout == "" || inspected.RestoreWith == "" {
		t.Fatal("the backup lost its writer", inspected, err)
	}
}
