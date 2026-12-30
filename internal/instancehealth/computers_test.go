package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func computerReport(stall float64, freeMB int64) computers.Report {
	return computers.Report{Host: "Desk", Answers: []computers.Answer{}, Reading: computers.Reading{
		Name: "WSL on Desk", MemoryTotalMB: 10000, MemoryFreeMB: freeMB, StallPercent: &stall, DiskTotalMB: 1000, DiskFreeMB: 500,
		Users: []computers.User{{Program: "java", MemoryMB: 3000, ChatKind: "claude", ChatID: "chat-1"}}, Groups: []computers.Group{},
	}}
}

// FireController tells the coordinator each time a computer gets short, holds
// and asks nobody until the steps are turned on, and never asks a paused
// worker (Ben, 24 Dec 2026).
func TestComputerReadingsReportThenAct(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home
	builder := f.create(base+"/workers", map[string]any{"name": "Builder"})
	paused := f.create(base+"/workers", map[string]any{"name": "Paused"})
	for worker, chat := range map[string]string{builder: "chat-1", paused: "chat-2"} {
		if _, err := f.store.DB().Exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'claude','DESK',?,'','','')`, f.home, worker, chat); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'')`, f.home, paused); err != nil {
		t.Fatal(err)
	}
	if w := f.do(http.MethodPut, base+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": f.observer, "expected_revision": 0}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	send := func(report computers.Report) computers.Order {
		t.Helper()
		w := f.do(http.MethodPost, base+"/wake/computer", f.admin, "", report)
		var order computers.Order
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &order) != nil || !order.Valid() {
			t.Fatal(w.Code, w.Body.String())
		}
		return order
	}
	told := func(want int, text string) {
		t.Helper()
		var count int
		var newest string
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce((SELECT body FROM inbox_messages WHERE recipient_worker_id=?1 AND body LIKE '%computer health%' ORDER BY rowid DESC LIMIT 1),'') FROM inbox_messages WHERE recipient_worker_id=?1 AND body LIKE '%computer health%'`, f.observer).Scan(&count, &newest); err != nil {
			t.Fatal(err)
		}
		if count != want || !strings.Contains(newest, text) {
			t.Fatalf("coordinator was told %d times, want %d with %q; newest: %s", count, want, text, newest)
		}
	}
	held := func(want int) {
		t.Helper()
		var got int
		if err := f.store.DB().QueryRow(`SELECT held FROM computers WHERE project_id=? AND host='desk'`, f.home).Scan(&got); err != nil || got != want {
			t.Fatalf("held=%d want %d (%v)", got, want, err)
		}
	}

	f.grant(f.home, "reader-token", "read")
	f.grant(f.home, "writer-token", "read", "write")
	if w := f.do(http.MethodPost, base+"/wake/computer", "writer-token", "", computerReport(0, 5000)); w.Code != http.StatusForbidden {
		t.Fatal("a worker login sent a reading", w.Code)
	}
	bad := computerReport(0, 5000)
	bad.Reading.Users[0].Program = "java -Dpassword=secret " + strings.Repeat("x", 60)
	if w := f.do(http.MethodPost, base+"/wake/computer", f.admin, "", bad); w.Code != http.StatusBadRequest {
		t.Fatal("a command line was accepted", w.Code)
	}

	if order := send(computerReport(0, 5000)); order.State != computers.OK {
		t.Fatal(order)
	}
	told(0, "")
	if order := send(computerReport(20, 2000)); order.State != computers.Tight || len(order.Asks) != 0 {
		t.Fatal("report-only asked a chat", order)
	}
	held(0)
	told(1, "Nothing was done")

	if w := f.do(http.MethodPut, base+"/settings/"+settingsmodel.ComputerSteps, f.admin, "", map[string]any{"scope": "project", "value": settingsmodel.Act, "expected_revision": 0}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	order := send(computerReport(20, 2000))
	if len(order.Asks) != 1 || order.Asks[0].ChatID != "chat-1" {
		t.Fatal("want one ask, for the worker who isn't paused", order)
	}
	held(1)
	told(2, "New workers for it now wait")
	if again := send(computerReport(20, 2000)); len(again.Asks) != 1 || again.Asks[0] != order.Asks[0] {
		t.Fatal("an unanswered ask was dropped", again)
	}
	answered := computerReport(50, 300)
	answered.Answers = []computers.Answer{{ID: order.Asks[0].ID, Told: true}}
	if order = send(answered); order.State != computers.Worse || len(order.Asks) != 1 || !strings.Contains(order.Asks[0].Text, "java") {
		t.Fatal(order)
	}
	told(3, "Worker Builder")

	w := f.do(http.MethodGet, base+"/health/computers", "reader-token", "", nil)
	var list computers.List
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 1 ||
		list.Items[0].State != computers.Worse || !list.Items[0].StepsOn || len(list.Items[0].Events) != 3 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := f.do(http.MethodGet, "/api/v1/projects/"+f.other+"/health/computers", f.admin, "", nil); !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatal("another project sees this one's computer", w.Body.String())
	}
}

// Readings that stop reach the user's phone as well as the coordinator, who
// may be on the computer that froze. A goodbye, a restart of FireController
// and another project that still hears the computer don't alert.
func TestQuietComputerAlertsTheUser(t *testing.T) {
	f := setup(t)
	f.route()
	start := time.Now().UTC()
	now := start
	var pushed []string
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if title := r.Header.Get("Title"); strings.Contains(title, "Computer not responding") {
			pushed = append(pushed, title)
		}
	}))
	defer receiver.Close()
	monitor := func() *instancehealth.Monitor {
		return instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		}, Pusher: instancehealth.NewPusher(receiver.URL, receiver.Client()), Now: func() time.Time { return now }})
	}
	check := func(m *instancehealth.Monitor, at time.Duration, want int) {
		t.Helper()
		now = start.Add(at)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(pushed) != want {
			t.Fatalf("after %s: pushed %q, want %d", at, pushed, want)
		}
	}
	send := func(project string, report computers.Report) {
		t.Helper()
		if w := f.do(http.MethodPost, "/api/v1/projects/"+project+"/wake/computer", f.admin, "", report); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	m := monitor()
	send(f.home, computerReport(0, 5000))
	send(f.other, computerReport(0, 5000))
	check(m, 4*time.Minute, 0)
	now = start.Add(10 * time.Minute)
	check(monitor(), 12*time.Minute, 0) // FireController itself was away
	check(m, 12*time.Minute, 1)
	check(m, 17*time.Minute, 1) // told once
	var operators int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE '%has gone quiet%'`, f.operator).Scan(&operators); err != nil || operators != 2 {
		t.Fatalf("without a coordinator, operators heard %d times, want once per project (%v)", operators, err)
	}
	send(f.home, computerReport(0, 5000)) // one project hears it again
	check(m, 4*time.Minute, 2)
	if !strings.HasPrefix(pushed[1], "Cleared: ") {
		t.Fatal(pushed)
	}
	bye := computerReport(0, 5000)
	bye.Stopping = true
	send(f.home, bye)
	send(f.other, bye)
	check(m, 20*time.Minute, 2)
	check(m, 8*24*time.Hour, 2)
	var left int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM computers`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d old computers are still listed (%v)", left, err)
	}
}
