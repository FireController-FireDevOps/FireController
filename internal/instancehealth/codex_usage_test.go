package instancehealth_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

func TestComputerCodexNoticeFollowsCurrentClaimAndRecovery(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home
	if _, err := f.store.DB().Exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex','DESK','thread','','','')`, f.home, f.operator); err != nil {
		t.Fatal(err)
	}
	report := computerReport(0, 5000)
	now := time.Now().Unix()
	report.Session = "private-session"
	report.Codex = &computers.CodexUsage{Sampled: now, Windows: []computers.UsageWindow{{Minutes: 300, Left: 0, Reset: now + 3600}}, Reached: true, Held: true, Expected: now + 3600, Balance: "42"}
	send := func() {
		t.Helper()
		if w := f.do("POST", base+"/wake/computer", f.admin, "", report); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	check := func(want bool) {
		t.Helper()
		w := f.do("GET", base+"/health/computers", f.admin, "", nil)
		var list computers.List
		if w.Code != 200 || strings.Contains(w.Body.String(), report.Session) || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
			t.Fatal(w.Code, w.Body.String())
		}
		item := list.Items[0]
		if (len(item.WaitingWorkers) == 1 && item.WaitingWorkers[0] == f.operator) != want || item.Codex == nil || item.Codex.Balance != "42" {
			t.Fatal(item)
		}
		// The same send key must reflect recovery without sending a second message.
		req := httptest.NewRequest("POST", base+"/messages", strings.NewReader(`{"recipient_worker_id":"`+f.operator+`","body":"hello"}`))
		req.Header.Set("Authorization", "Bearer "+f.admin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-FC-Worker", f.observer)
		req.Header.Set("X-FC-Worker-Notice", "1")
		req.Header.Set("Idempotency-Key", "check-codex-usage")
		w = httptest.NewRecorder()
		f.mux.ServeHTTP(w, req)
		if w.Code != 201 || strings.Contains(w.Body.String(), "Expected back") != want || strings.Contains(w.Body.String(), "out_of_usage") != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	send()
	check(true)
	for _, kind := range []string{"claude", "codex"} {
		if _, err := f.store.DB().Exec("UPDATE worker_wake_locations SET kind=? WHERE worker_id=?", kind, f.operator); err != nil {
			t.Fatal(err)
		}
		check(kind == "codex")
	}
	report.Codex.Reached, report.Codex.Held = false, false
	send()
	check(false)
}

func TestComputerClaudeUsageIsPassive(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home
	report := computerReport(0, 5000)
	now := time.Now().Unix()
	report.Claude = &computers.ClaudeUsage{Sampled: now - 4800, Windows: []computers.ClaudeWindow{{Minutes: 300, Left: 0, Reset: now + 300}, {Minutes: 10080, Left: 35.5, Reset: now + 48000}}}
	if w := f.do("POST", base+"/wake/computer", f.admin, "", report); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := f.do("GET", base+"/health/computers", f.admin, "", nil)
	var list computers.List
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	c := list.Items[0]
	if c.Claude == nil || c.Claude.Sampled != now-4800 || len(c.Claude.Windows) != 2 || c.Claude.Windows[1].Left != 35.5 || c.HoldUntil != 0 || c.Codex != nil || len(c.WaitingWorkers) != 0 {
		t.Fatal(c)
	}
	report.Claude.Windows[1].Left = -1
	if w := f.do("POST", base+"/wake/computer", f.admin, "", report); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
}
