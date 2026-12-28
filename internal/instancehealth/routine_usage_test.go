package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

func TestRoutineUsageNotice(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home
	if w := f.do(http.MethodPut, base+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": f.observer, "expected_revision": 0}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := f.store.DB().Exec(stmt, f.home, f.observer); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'routine','','trig_one','','','')`)
	report := computerReport(0, 5000)
	now := time.Now().Unix()
	report.Session = "sample"
	u := &computers.CodexUsage{Sampled: now - 30, Windows: []computers.UsageWindow{{Minutes: 10080, Left: 0, Reset: now + 3600}}, Reached: true, Held: true, Expected: now + 3600}
	report.Codex = u
	send := func(want int, text string) string {
		t.Helper()
		w := f.do("POST", base+"/wake/computer", f.admin, "", report)
		var order computers.Order
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &order) != nil || !order.Valid() {
			t.Fatal(w.Code, w.Body.String())
		}
		var count int
		var body string
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(group_concat(body),'') FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE 'Codex %'`, f.observer).Scan(&count, &body); err != nil || count != want || !strings.Contains(body, text) {
			t.Fatalf("notices %d %q: %v", count, body, err)
		}
		return order.UsageRoutine
	}
	send(0, "") // no machine opt-in
	report.UsageRoutine = "?"
	if send(0, "") != "trig_one" {
		t.Fatal("missing routine")
	}
	report.UsageRoutine = "trig_elsewhere"
	send(0, "")
	report.UsageRoutine = "trig_one"
	exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'')`)
	send(0, "")
	exec(`DELETE FROM worker_pause_state WHERE project_id=? AND worker_id=?`)
	send(1, "out of usage")
	u.Sampled++
	send(1, "Messages wait")
	report.Session, report.Codex = "", nil
	send(1, "")
	report.Session, report.Codex = "restarted", u
	report.UsageRoutine = "*"
	send(1, "")
	u.Sampled++
	u.Held, u.Reached, u.Expected, u.Windows[0].Left = false, false, 0, 100
	send(2, "usage again")
	send(2, "")
	u.Sampled++
	u.Windows[0].Left = 15
	send(3, "15%")
	u.Sampled++
	u.Windows[0].Reset += 30
	send(3, "")
	u.Sampled++
	u.Windows[0].Reset += 604800
	send(4, "")
	exec(`UPDATE worker_wake_locations SET kind='claude',host='DESK' WHERE project_id=? AND worker_id=?`)
	u.Sampled++
	u.Reached, u.Held = true, true
	send(4, "")
}
