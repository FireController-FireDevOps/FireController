package computers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

var team = []Chat{
	{WorkerID: "worker_a", Name: "Builder", Kind: "claude", Target: "chat-a"},
	{WorkerID: "worker_b", Name: "Tester", Kind: "codex", Target: "chat-b"},
}

func reading(stall float64, freeMB int64) Report {
	return Report{Host: "desk", Answers: []Answer{}, Reading: Reading{
		Name: "WSL on desk", MemoryTotalMB: 10000, MemoryFreeMB: freeMB, StallPercent: &stall, DiskTotalMB: 1000, DiskFreeMB: 500,
		Users: []User{{Program: "java", MemoryMB: 3000, ChatKind: "claude", ChatID: "chat-a"}}, Groups: []Group{},
	}}
}

// step stores and reloads the record, as the server does between readings.
func step(t *testing.T, r *Record, minute int, report Report, steps bool) []Notice {
	t.Helper()
	if !report.Valid() {
		t.Fatalf("invalid report %+v", report)
	}
	notices := r.Apply(start.Add(time.Duration(minute)*time.Minute), report, steps, team)
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	*r = Record{}
	if err := json.Unmarshal(body, r); err != nil {
		t.Fatal(err)
	}
	return notices
}

func want(t *testing.T, notices []Notice, parts ...string) {
	t.Helper()
	if len(notices) != 1 || notices[0].WorkerID != "" {
		t.Fatalf("want one coordinator notice, got %+v", notices)
	}
	for _, part := range parts {
		if !strings.Contains(notices[0].Body, part) {
			t.Fatalf("notice lacks %q: %s", part, notices[0].Body)
		}
	}
}

func silent(t *testing.T, notices []Notice) {
	t.Helper()
	if len(notices) != 0 {
		t.Fatalf("unexpected notices %+v", notices)
	}
}

func TestLevel(t *testing.T) {
	disk := reading(0, 5000)
	disk.Reading.DiskFreeMB = 40
	group := reading(0, 5000)
	group.Reading.Groups = []Group{{Name: "chats.service", MemoryMB: 3000, LimitMB: 3000, StallPercent: 45}}
	unmeasured := reading(0, 300)
	unmeasured.Reading.StallPercent = nil
	for name, test := range map[string]struct {
		report Report
		want   string
	}{
		"fine": {reading(9, 1000), OK}, "stalled": {reading(10, 2400), Tight}, "stalled with memory free": {reading(60, 2500), OK}, "little memory": {reading(0, 999), Tight},
		"very stalled": {reading(40, 2400), Worse}, "almost none": {reading(0, 399), Worse}, "disk": {disk, Tight},
		"a group at its own limit": {group, Worse}, "stall not measured": {unmeasured, Worse},
	} {
		if got := test.report.Reading.Level(false); got != test.want {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
	if saw := group.Reading.Saw(team); !strings.Contains(saw, "chats.service is stalled 45%, using 2.9 GB of its 2.9 GB limit") || !strings.Contains(saw, "java, 2.9 GB, worker Builder") {
		t.Fatal(saw)
	}
}

// The five alerts from one PC on 24 to 26 Dec 2026 were jobs held back at
// their own limits and short bursts, and the chats' group hardly stalled. The first
// freeze that night and the overloaded PC of 23 Dec were real; their stall and
// free memory were measured, their group sizes are estimates.
func TestStallCountsWhereMemoryIsShortOrWhenItLasts(t *testing.T) {
	pc := func(stall float64, freeMB int64, group string, groupStall float64, memoryMB, limitMB int64) Report {
		report := reading(stall, freeMB)
		report.Reading.MemoryTotalMB = 9947
		report.Reading.Groups = []Group{{Name: group, MemoryMB: memoryMB, LimitMB: limitMB, StallPercent: groupStall, LimitHits: 86593}}
		return report
	}
	for name, report := range map[string]Report{
		"24 Dec 15:58": pc(14, 3994, "app.slice", 14, 7885, 8960), "25 Dec 05:25": pc(11, 6758, "app.slice", 11, 3789, 8960),
		"25 Dec 12:21": pc(8, 7782, "app.slice", 11, 7782, 8960), "26 Dec 03:55": pc(11, 7987, "app.slice", 7, 4198, 8960),
		"26 Dec 04:00": pc(10, 7987, "app.slice", 4, 4198, 8960),
	} {
		var r Record
		for minute := range 4 { // the longest of them lasted under four minutes
			if notices := step(t, &r, minute, report, true); len(notices) != 0 {
				t.Errorf("%s: %+v", name, notices)
			}
		}
		silent(t, step(t, &r, 4, reading(0, 5000), true))
		silent(t, step(t, &r, 5, report, true)) // a new stall starts from nothing
		silent(t, step(t, &r, 9, report, true))
	}

	var froze Record
	want(t, step(t, &froze, 0, pc(13, 5400, "claude-rc.service", 13, 3070, 3072), true), "getting tight", "claude-rc.service is stalled 13%")
	want(t, step(t, &froze, 1, pc(60, 5400, "claude-rc.service", 60, 3072, 3072), true), "getting worse")

	var overloaded Record
	report := pc(56, 2795, "app.slice", 40, 6000, 8960)
	for minute := range 5 {
		silent(t, step(t, &overloaded, minute, report, true))
	}
	want(t, step(t, &overloaded, 5, report, true), "very short of memory. It has kept stalling for 5 minutes. Stalled on memory 56%")
}

func TestReportOnlySaysWhatItWouldDoAndAsksNobody(t *testing.T) {
	var r Record
	silent(t, step(t, &r, 0, reading(0, 5000), false))
	want(t, step(t, &r, 1, reading(20, 2000), false), "getting tight", "Nothing was done", "would have held back new workers there and asked 2 workers")
	silent(t, step(t, &r, 2, reading(20, 2000), false))
	want(t, step(t, &r, 3, reading(50, 500), false), "getting worse", "Nothing was done", "would have asked worker Builder")
	if r.Held() || len(r.Pending) != 0 {
		t.Fatalf("report-only acted: %+v", r)
	}
	silent(t, step(t, &r, 4, reading(0, 5000), false))
	want(t, step(t, &r, 7, reading(0, 5000), false), "recovered, 3 minutes after", "without FireController")
	if r.State != OK || len(r.Pending) != 0 || len(r.Events) != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestStepsHoldAskAndCarryOn(t *testing.T) {
	var r Record
	want(t, step(t, &r, 0, reading(20, 2000), true), "New workers for it now wait")
	if !r.Held() || len(r.Pending) != 2 {
		t.Fatalf("%+v", r)
	}
	// One chat was working and one was not; an unanswered ask stays.
	answered := reading(50, 300)
	answered.Answers = []Answer{{ID: r.Pending[0].ID, Told: true}, {ID: r.Pending[1].ID}, {ID: "unknown", Told: true}}
	want(t, step(t, &r, 1, answered, true), "Worker Builder")
	if len(r.Pending) != 1 || r.Pending[0].ChatID != "chat-a" || !strings.Contains(r.Pending[0].Text, "java in your chat") {
		t.Fatalf("%+v", r.Pending)
	}
	if order := (Order{State: r.State, Asks: r.Pending}); !order.Valid() {
		t.Fatalf("invalid order %+v", order)
	}
	silent(t, step(t, &r, 2, reading(20, 2000), true))
	want(t, step(t, &r, 16, reading(20, 2000), true), "has now been short for 16 minutes", "not helped; the helper reported passing on 1 request")
	silent(t, step(t, &r, 40, reading(20, 2000), true))
	silent(t, step(t, &r, 41, reading(0, 5000), true))
	// A bad reading in between starts the calm again.
	silent(t, step(t, &r, 42, reading(12, 5000), true))
	silent(t, step(t, &r, 43, reading(0, 5000), true))
	silent(t, step(t, &r, 45, reading(0, 5000), true))
	notices := step(t, &r, 46, reading(0, 5000), true)
	if len(notices) != 2 || notices[0].WorkerID != "worker_a" {
		t.Fatalf("%+v", notices)
	}
	want(t, notices[1:], "New workers can start there again", "The helper reported passing on 1 request")
	if r.Held() || len(r.Pending) != 1 || r.Pending[0].ChatID != "chat-b" || !strings.Contains(r.Pending[0].Text, "recovered") {
		t.Fatalf("%+v", r)
	}
}

func TestStraightToWorseIsOneNotice(t *testing.T) {
	var r Record
	want(t, step(t, &r, 0, reading(60, 300), true), "very short of memory", "New workers for it now wait", "Worker Builder")
	r = Record{}
	stranger := reading(60, 300)
	stranger.Reading.Users[0].ChatID = "somebody-else"
	want(t, step(t, &r, 0, stranger, true), "in Claude chat somebody-else", "cannot ask it to stop")
}

func TestTurningStepsOnOrOffDuringTrouble(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), false)
	want(t, step(t, &r, 1, reading(20, 2000), true), "New workers for it now wait")
	silent(t, step(t, &r, 2, reading(20, 2000), false))
	if r.Held() || len(r.Pending) != 0 {
		t.Fatalf("steps off still acts: %+v", r)
	}
	// Those already asked still hear that it is over.
	step(t, &r, 3, reading(0, 5000), false)
	want(t, step(t, &r, 6, reading(0, 5000), false), "told to carry on")
	if len(r.Pending) != 2 {
		t.Fatalf("%+v", r.Pending)
	}
}

func TestQuietBackAndStopping(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	notice := r.GoQuiet(start.Add(6 * time.Minute))
	if r.State != Quiet || !strings.Contains(notice.Body, "no reading for 6 minutes. It was already tight.") {
		t.Fatalf("%s %+v", notice.Body, r)
	}
	want(t, step(t, &r, 20, reading(0, 5000), true), "is back after 20 minutes")
	step(t, &r, 23, reading(0, 5000), true)
	if r.State != OK || len(r.Pending) != 2 {
		t.Fatalf("those asked were not told: %+v", r)
	}
	bye := reading(0, 5000)
	bye.Stopping = true
	silent(t, step(t, &r, 24, bye, true))
	if r.State != Off {
		t.Fatal(r.State)
	}
	silent(t, step(t, &r, 90, reading(0, 5000), true))
	if r.State != OK {
		t.Fatal(r.State)
	}
}

func TestEventsAreBounded(t *testing.T) {
	var r Record
	for minute := 0; minute < 400; minute += 10 {
		step(t, &r, minute, reading(20, 2000), false)
		step(t, &r, minute+4, reading(0, 5000), false)
		step(t, &r, minute+8, reading(0, 5000), false)
	}
	if len(r.Events) != maxEvents || r.Events[0].State != OK {
		t.Fatalf("%d events, newest %+v", len(r.Events), r.Events[0])
	}
}

func TestInvalidReports(t *testing.T) {
	for name, change := range map[string]func(*Report){
		"host": func(r *Report) { r.Host = "a b" }, "name": func(r *Report) { r.Reading.Name = "a\nb" },
		"free above total": func(r *Report) { r.Reading.MemoryFreeMB = 10001 }, "no memory": func(r *Report) { r.Reading.MemoryTotalMB, r.Reading.MemoryFreeMB = 0, 0 },
		"stall": func(r *Report) { *r.Reading.StallPercent = 101 }, "command line": func(r *Report) { r.Reading.Users[0].Program = strings.Repeat("x", 65) },
		"half a chat": func(r *Report) { r.Reading.Users[0].ChatKind = "" }, "missing users": func(r *Report) { r.Reading.Users = nil },
		"group": func(r *Report) { r.Reading.Groups = []Group{{Name: "g"}} }, "answer": func(r *Report) { r.Answers = []Answer{{}} },
	} {
		report := reading(0, 5000)
		change(&report)
		if report.Valid() {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestFullComputerOrderIncludesFinishRequest(t *testing.T) {
	chats := []Chat{team[0]}
	for i := 1; i < maxAnswers; i++ {
		chats = append(chats, Chat{WorkerID: fmt.Sprintf("worker_%d", i), Kind: "codex", Target: fmt.Sprintf("chat-%d", i)})
	}
	var r Record
	r.Apply(start, reading(60, 300), true, chats)
	if len(r.Pending) != len(chats) || !(Order{State: r.State, Asks: r.Pending}).Valid() {
		t.Fatalf("invalid order for %d chats", len(chats))
	}
	seen := map[string]bool{}
	for _, ask := range r.Pending {
		if seen[ask.ChatID] || strings.Contains(ask.Text, "java in your chat") != (ask.ChatID == team[0].Target) {
			t.Fatalf("duplicate or misdirected request: %+v", ask)
		}
		seen[ask.ChatID] = true
	}
}

func TestComputerRequestsRespectChangedClaims(t *testing.T) {
	var r Record
	r.Apply(start, reading(20, 2000), true, team)
	active := team[1:] // the first worker paused, retired or moved its chat
	r.Apply(start.Add(time.Minute), reading(20, 2000), true, active)
	if len(r.Pending) != 1 || r.Pending[0].ChatID != team[1].Target {
		t.Errorf("retried an ineligible chat: %+v", r.Pending)
	}
	r.Apply(start.Add(2*time.Minute), reading(0, 5000), true, active)
	r.Apply(start.Add(2*time.Minute+calmFor), reading(0, 5000), true, active)
	if len(r.Pending) != 1 || r.Pending[0].ChatID != team[1].Target || !strings.Contains(r.Pending[0].Text, "recovered") {
		t.Errorf("wrong recovery recipients: %+v", r.Pending)
	}
}

func TestNewEpisodeSupersedesPendingRecovery(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	step(t, &r, 1, reading(0, 5000), true)
	step(t, &r, 4, reading(0, 5000), true)
	if r.Episode != nil || len(r.Pending) != len(team) {
		t.Fatalf("expected a pending recovery, got %+v", r)
	}
	// The helper lost the recovery response, so the next reading has no answers.
	step(t, &r, 5, reading(20, 2000), true)
	if !r.Held() || len(r.Pending) != len(team) {
		t.Fatalf("expected only the new hold, got %+v", r.Pending)
	}
	for _, ask := range r.Pending {
		if !strings.Contains(ask.Text, "don't start anything heavy") {
			t.Fatalf("stale recovery: %+v", ask)
		}
	}
}

func TestComputerReportsRequestsNotDistinctWorkers(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	first := reading(50, 300)
	first.Answers = []Answer{{ID: r.Pending[0].ID, Told: true}, {ID: r.Pending[1].ID}}
	step(t, &r, 1, first, true)
	if len(r.Pending) != 1 || r.Pending[0].ChatID != team[0].Target {
		t.Fatal(r.Pending)
	}
	second := reading(0, 5000)
	second.Answers = []Answer{{ID: r.Pending[0].ID, Told: true}}
	step(t, &r, 2, second, true)
	notices := step(t, &r, 5, reading(0, 5000), true)
	if len(notices) != 2 || notices[0].WorkerID != team[0].WorkerID {
		t.Fatal(notices)
	}
	want(t, notices[1:], "The helper reported passing on 2 requests")
	if strings.Contains(notices[1].Body, "2 workers") {
		t.Fatal(notices)
	}
}

func TestSupersededHoldLateAcknowledgementCountsOnce(t *testing.T) {
	for _, told := range []bool{true, false} {
		t.Run(fmt.Sprint(told), func(t *testing.T) {
			var r Record
			step(t, &r, 0, reading(20, 2000), true)
			hold := r.Pending[0]
			step(t, &r, 1, reading(50, 300), true)
			if len(r.Episode.SupersededHoldIDs) != 1 || r.Episode.SupersededHoldIDs[0] != hold.ID {
				t.Fatal("superseded hold identity lost", r)
			}
			answer := reading(50, 300)
			answer.Answers = []Answer{{ID: hold.ID, Told: told}, {ID: hold.ID, Told: true}, {ID: "unknown", Told: true}}
			step(t, &r, 2, answer, true)
			wantCount := 0
			if told {
				wantCount = 1
			}
			if r.Episode.Told != wantCount || len(r.Episode.SupersededHoldIDs) != 0 {
				t.Fatal("late hold answer not settled exactly once", r)
			}
			for _, ask := range r.Pending {
				if ask.ID == hold.ID {
					t.Fatal("superseded hold was replayed", ask)
				}
			}
			step(t, &r, 3, reading(0, 5000), true)
			notices := step(t, &r, 6, reading(0, 5000), true)
			if len(notices) != 2 || notices[0].WorkerID != team[0].WorkerID || len(r.Pending) != 1 || r.Pending[0].ChatID != team[1].Target {
				t.Fatal("recovery recipients changed", r, notices)
			}
			want(t, notices[1:], "The helper reported passing on "+requests(wantCount))
		})
	}
}

func TestPendingRecoverySurvivesQuietAndStop(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	step(t, &r, 1, reading(0, 5000), true)
	step(t, &r, 4, reading(0, 5000), true)
	if r.Episode != nil || len(r.Pending) != 2 {
		t.Fatal(r)
	}
	first, second := r.Pending[0], r.Pending[1]
	// The helper lost its recovery response, then went quiet.
	r.GoQuiet(start.Add(10 * time.Minute))
	want(t, step(t, &r, 20, reading(0, 5000), true), "is back")
	if len(r.Pending) != 2 || r.Pending[0] != first || r.Pending[1] != second {
		t.Fatal("recovery requests changed after silence", r.Pending)
	}
	bye := reading(0, 5000)
	bye.Stopping = true
	bye.Answers = []Answer{{ID: first.ID, Told: true}}
	silent(t, step(t, &r, 21, bye, true))
	if r.State != Off || len(r.Pending) != 1 || r.Pending[0] != second {
		t.Fatal("unanswered recovery changed on stop", r)
	}
	silent(t, step(t, &r, 30, reading(0, 5000), true))
	if len(r.Pending) != 1 || r.Pending[0] != second {
		t.Fatal("unanswered recovery changed after restart", r)
	}
	step(t, &r, 31, reading(20, 2000), true)
	if r.Episode == nil || len(r.Pending) != 2 {
		t.Fatal(r)
	}
	for _, ask := range r.Pending {
		if ask.ID == first.ID || ask.ID == second.ID || !strings.Contains(ask.Text, "don't start anything heavy") {
			t.Fatal("stale recovery in a new episode", ask)
		}
	}
}

func TestStoppingDuringPressurePreservesRecoveryRecipients(t *testing.T) {
	for _, finish := range []bool{false, true} {
		t.Run(fmt.Sprint(finish), func(t *testing.T) {
			var r Record
			pressure := reading(20, 2000)
			if finish {
				pressure = reading(50, 300)
			}
			step(t, &r, 0, pressure, true)
			calm := reading(0, 5000)
			for _, ask := range r.Pending {
				calm.Answers = append(calm.Answers, Answer{ID: ask.ID, Told: true})
			}
			step(t, &r, 1, calm, true)
			bye := reading(0, 5000)
			bye.Stopping = true
			silent(t, step(t, &r, 2, bye, true))
			if r.State != Off || r.Episode == nil || !r.Episode.Calm.IsZero() || len(r.Pending) != 0 {
				t.Fatal("stop lost episode or retained old calm", r)
			}
			if finish {
				// The largest user has changed while the helper was stopped. A
				// retained finish recipient must not disappear on a Worse report.
				pressure.Reading.Users[0].ChatKind = team[1].Kind
				pressure.Reading.Users[0].ChatID = team[1].Target
				want(t, step(t, &r, 20, pressure, true), "The last step has not helped")
				if r.Episode.Finish == nil || r.Episode.Finish.WorkerID != team[0].WorkerID {
					t.Fatal("original finish recipient lost", r.Episode)
				}
			}
			silent(t, step(t, &r, 21, reading(0, 5000), true))
			silent(t, step(t, &r, 23, reading(0, 5000), true))
			notices := step(t, &r, 24, reading(0, 5000), true)
			wantCount := 2
			if finish {
				wantCount = 1
				if len(notices) != 2 || notices[0].WorkerID != team[0].WorkerID {
					t.Fatal("finish recipient didn't hear recovery", notices)
				}
			}
			if r.State != OK || r.Episode != nil || len(r.Pending) != wantCount {
				t.Fatal("recovery recipients lost", r)
			}
			for _, ask := range r.Pending {
				if !strings.Contains(ask.Text, "recovered") {
					t.Fatal("wrong recovery request", ask)
				}
			}
		})
	}
}

func TestReenabledStepsResumeOnlyUnansweredPressureAsks(t *testing.T) {
	for _, worse := range []bool{false, true} {
		t.Run(fmt.Sprint(worse), func(t *testing.T) {
			var r Record
			pressure := reading(20, 2000)
			if worse {
				pressure = reading(50, 300)
			}
			step(t, &r, 0, pressure, true)
			if len(r.Pending) != 2 {
				t.Fatal(r.Pending)
			}
			var first, second Ask
			for _, ask := range r.Pending {
				if ask.ChatID == team[0].Target {
					first = ask
				} else {
					second = ask
				}
			}
			silent(t, step(t, &r, 1, pressure, false))
			if r.Held() || len(r.Pending) != 0 || len(r.Episode.Suppressed) != 2 {
				t.Fatal(r)
			}
			ack := pressure
			ack.Answers = []Answer{{ID: second.ID, Told: true}}
			silent(t, step(t, &r, 2, ack, false))
			silent(t, step(t, &r, 3, pressure, true))
			if !r.Held() || len(r.Pending) != 1 || r.Pending[0] != first || len(r.Episode.Suppressed) != 0 || r.Episode.Told != 1 {
				t.Fatal("wrong resumed requests", r)
			}
			silent(t, step(t, &r, 4, ack, true))
			if len(r.Pending) != 1 || r.Pending[0] != first || r.Episode.Told != 1 {
				t.Fatal("duplicate response or replaced request", r)
			}
			ack.Answers = []Answer{{ID: first.ID, Told: true}}
			silent(t, step(t, &r, 5, ack, true))
			if len(r.Pending) != 0 || r.Episode.Told != 2 {
				t.Fatal("resumed answer not settled", r)
			}
		})
	}
}

func TestCalmReenableDoesNotSendSuppressedPressure(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	old := r.Pending[0].ID
	step(t, &r, 1, reading(20, 2000), false)
	silent(t, step(t, &r, 2, reading(0, 5000), true))
	if len(r.Pending) != 0 {
		t.Fatal("stale pressure request", r.Pending)
	}
	want(t, step(t, &r, 5, reading(0, 5000), true), "recovered")
	if r.Episode != nil || len(r.Pending) != 2 {
		t.Fatal("recovery recipients lost", r)
	}
	for _, ask := range r.Pending {
		if ask.ID == old || !strings.Contains(ask.Text, "recovered") {
			t.Fatal("wrong recovery request", ask)
		}
	}
}

func TestSuppressedPressureResumesEligibleClaimAfterStop(t *testing.T) {
	var r Record
	pressure := reading(20, 2000)
	step(t, &r, 0, pressure, true)
	step(t, &r, 1, pressure, false)
	if len(r.Episode.Suppressed) != 2 {
		t.Fatal(r)
	}
	// Only the second worker remains eligible. Resume only that chat.
	active := team[1:]
	silent(t, r.Apply(start.Add(2*time.Minute), pressure, true, active))
	if len(r.Pending) != 1 || r.Pending[0].ChatID != active[0].Target {
		t.Fatal("moved claim was requeued", r.Pending)
	}
	old := r.Pending[0].ID
	silent(t, r.Apply(start.Add(3*time.Minute), pressure, false, active))
	bye := reading(0, 5000)
	bye.Stopping = true
	silent(t, r.Apply(start.Add(4*time.Minute), bye, false, active))
	if r.Episode == nil || len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0].ID != old || len(r.Pending) != 0 {
		t.Fatal("stopping lost suppressed pressure or recovery recipients", r)
	}
	silent(t, r.Apply(start.Add(5*time.Minute), pressure, true, active))
	if len(r.Pending) != 1 || r.Pending[0].ID != old {
		t.Fatal("same pressure did not restore unanswered order", r.Pending)
	}
	silent(t, r.Apply(start.Add(6*time.Minute), reading(0, 5000), true, active))
	want(t, r.Apply(start.Add(9*time.Minute), reading(0, 5000), true, active), "recovered")
	if r.Episode != nil || len(r.Pending) != 1 || r.Pending[0].ChatID != active[0].Target ||
		r.Pending[0].ID == old || !strings.Contains(r.Pending[0].Text, "recovered") {
		t.Fatal("wrong recovery after stop", r)
	}
}

func TestLostPressureOrderSurvivesQuietOrStopping(t *testing.T) {
	for _, stopping := range []bool{false, true} {
		t.Run(fmt.Sprint(stopping), func(t *testing.T) {
			var r Record
			worse := reading(50, 300)
			step(t, &r, 0, worse, true)
			if len(r.Pending) != 2 {
				t.Fatal(r.Pending)
			}
			var finish, hold Ask
			for _, ask := range r.Pending {
				if ask.ChatID == team[0].Target {
					finish = ask
				} else {
					hold = ask
				}
			}
			if stopping {
				bye := reading(0, 5000)
				bye.Stopping = true
				silent(t, step(t, &r, 1, bye, true))
			} else {
				r.GoQuiet(start.Add(6 * time.Minute))
			}
			if r.Episode == nil || len(r.Pending) != 0 || len(r.Episode.Suppressed) != 2 {
				t.Fatal("lost orders were discarded or sent during absence", r)
			}
			notices := step(t, &r, 8, reading(0, 5000), true)
			if stopping {
				silent(t, notices)
			} else {
				want(t, notices, "is back")
			}
			if len(r.Pending) != 0 {
				t.Fatal("unconfirmed pressure replayed", r.Pending)
			}
			silent(t, step(t, &r, 9, reading(20, 2000), true))
			if len(r.Pending) != 1 || r.Pending[0] != hold || len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0] != finish {
				t.Fatal("Tight reading restored wrong orders", r)
			}
			// The helper acknowledges the lost hold order while the stronger
			// finish order is still suppressed, then pressure returns to Worse.
			worse.Answers = []Answer{{ID: hold.ID, Told: true}}
			silent(t, step(t, &r, 10, worse, true))
			if len(r.Pending) != 1 || r.Pending[0] != finish || len(r.Episode.Suppressed) != 0 || r.Episode.Told != 1 {
				t.Fatal("same finish order not restored exactly once", r)
			}
		})
	}
}

func TestDeferredFinishRunsOnceWhenStepsResume(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	old := append([]Ask(nil), r.Pending...)
	worse := reading(50, 300)
	want(t, step(t, &r, 1, worse, false), "getting worse", "would have asked")
	if r.State != Worse || r.Episode.finishStepped() || len(r.Pending) != 0 || len(r.Episode.Suppressed) != 2 {
		t.Fatal("report-only escalation acted", r)
	}
	want(t, step(t, &r, 2, worse, true), "still very short", "will be asked to finish")
	if !r.Episode.finishStepped() || r.Episode.Finish == nil || len(r.Pending) != 2 {
		t.Fatal("second step not run", r)
	}
	var finish Ask
	for _, ask := range r.Pending {
		if ask.ChatID == team[0].Target {
			finish = ask
			if ask.ID == old[0].ID || !strings.Contains(ask.Text, "finish it soon") {
				t.Fatal("old hold not replaced", ask)
			}
		}
	}
	silent(t, step(t, &r, 3, worse, true))
	if len(r.Pending) != 2 || r.Pending[1] != finish {
		t.Fatal("second step duplicated", r.Pending)
	}
	worse.Answers = []Answer{{ID: finish.ID, Told: true}}
	silent(t, step(t, &r, 4, worse, true))
	silent(t, step(t, &r, 5, worse, false))
	silent(t, step(t, &r, 6, worse, true))
	if len(r.Pending) != 1 || r.Pending[0] != old[1] || r.Episode.Told != 1 {
		t.Fatal("acknowledged finish was reissued", r)
	}
}

func TestLostRecoverySurvivesReportOnlyPressure(t *testing.T) {
	var r Record
	step(t, &r, 0, reading(20, 2000), true)
	calm := reading(0, 5000)
	for _, ask := range r.Pending {
		calm.Answers = append(calm.Answers, Answer{ID: ask.ID, Told: true})
	}
	step(t, &r, 1, calm, true)
	step(t, &r, 4, reading(0, 5000), true)
	first, second := r.Pending[0], r.Pending[1]
	want(t, step(t, &r, 5, reading(20, 2000), false), "Nothing was done")
	if r.Episode == nil || r.Episode.Acted || len(r.Pending) != 2 || r.Pending[0] != first || r.Pending[1] != second {
		t.Fatal("report-only episode lost recovery", r)
	}
	ack := reading(50, 300)
	ack.Answers = []Answer{{ID: first.ID, Told: true}}
	want(t, step(t, &r, 6, ack, false), "would have asked")
	if len(r.Pending) != 1 || r.Pending[0] != second || len(r.Episode.Suppressed) != 0 || r.Episode.Told != 0 {
		t.Fatal("report-only suppression or ack confused recovery with pressure", r)
	}
	r.GoQuiet(start.Add(12 * time.Minute))
	want(t, step(t, &r, 20, reading(0, 5000), false), "is back")
	bye := reading(0, 5000)
	bye.Stopping = true
	silent(t, step(t, &r, 21, bye, false))
	silent(t, step(t, &r, 30, reading(0, 5000), false))
	want(t, step(t, &r, 33, reading(0, 5000), false), "without FireController")
	if r.Episode != nil || len(r.Pending) != 1 || r.Pending[0] != second {
		t.Fatal("report-only recovery discarded older recovery order", r)
	}
	want(t, step(t, &r, 34, reading(20, 2000), false), "Nothing was done")
	want(t, step(t, &r, 35, reading(20, 2000), true), "New workers")
	if !r.Held() || len(r.Pending) != 2 {
		t.Fatal("enabled hold did not supersede recovery", r)
	}
	for _, ask := range r.Pending {
		if ask.ID == first.ID || ask.ID == second.ID || !strings.Contains(ask.Text, "don't start anything heavy") {
			t.Fatal("stale recovery survived a new enabled hold", ask)
		}
	}
}

func TestFinishPrioritizesBiggestChatOutsideBoundedHoldRoster(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			chats := make([]Chat, 0, maxAnswers+1)
			for i := range maxAnswers {
				chats = append(chats, Chat{WorkerID: fmt.Sprintf("worker_%d", i), Kind: "codex", Target: fmt.Sprintf("chat-%d", i)})
			}
			chats = append(chats, team[0]) // biggest user is beyond the hold cap.
			var r Record
			var displaced Ask
			if !fresh {
				r.Apply(start, reading(20, 2000), true, chats)
				displaced = r.Pending[maxAnswers-1]
			}
			r.Apply(start.Add(time.Minute), reading(50, 300), true, chats)
			if r.Episode.Finish == nil || r.Episode.Finish.WorkerID != team[0].WorkerID ||
				len(r.Pending) != maxAnswers || !(Order{State: r.State, Asks: r.Pending}).Valid() {
				t.Fatal("bounded order lost its finish request", r)
			}
			seen := map[string]bool{}
			var finish Ask
			for _, ask := range r.Pending {
				if seen[ask.ChatID] {
					t.Fatal("duplicate chat", ask)
				}
				seen[ask.ChatID] = true
				if strings.Contains(ask.Text, "finish it soon") {
					finish = ask
				}
			}
			if finish.ChatID != team[0].Target {
				t.Fatal("no stronger request for biggest chat", r.Pending)
			}
			answer := reading(50, 300)
			if !fresh {
				answer.Answers = []Answer{{ID: displaced.ID, Told: true}, {ID: displaced.ID, Told: true}}
			} else if len(r.Episode.SupersededHoldIDs) != 0 {
				t.Fatal("unsent holds retained", r)
			}
			r.Apply(start.Add(2*time.Minute), answer, true, chats)
			if !fresh && r.Episode.Told != 1 {
				t.Fatal("displaced hold answer lost or counted twice", r)
			}
			if len(r.Pending) != maxAnswers || r.Pending[len(r.Pending)-1] != finish {
				t.Fatal("stronger request duplicated", r.Pending)
			}
			r.Apply(start.Add(3*time.Minute), reading(0, 5000), true, chats)
			notices := r.Apply(start.Add(6*time.Minute), reading(0, 5000), true, chats)
			if len(notices) != 2 || notices[0].WorkerID != team[0].WorkerID {
				t.Fatal("finish worker lost recovery", notices)
			}
			wantCount := maxAnswers
			if fresh {
				// One hold was displaced before any reply. Do not send a
				// recovery to that chat; after an earlier reply it may have heard.
				wantCount--
			}
			if len(r.Pending) != wantCount || !(Order{State: r.State, Asks: r.Pending}).Valid() {
				t.Fatal("wrong recovery recipients", r.Pending)
			}
			for _, ask := range r.Pending {
				if !strings.Contains(ask.Text, "recovered") || ask.ChatID == team[0].Target ||
					(fresh && ask.ChatID == chats[maxAnswers-1].Target) {
					t.Fatal("stale or duplicate recovery", ask)
				}
			}
		})
	}
}

func TestElapsedQuietGapBreaksCalmWithoutMonitorScan(t *testing.T) {
	for _, gap := range []int{5, 10} {
		t.Run(fmt.Sprint(gap), func(t *testing.T) {
			var r Record
			step(t, &r, 0, reading(20, 2000), true)
			old := r.Episode.Started
			first := r.Pending[0].ID
			calm := reading(0, 5000)
			calm.Answers = []Answer{{ID: first, Told: true}}
			silent(t, step(t, &r, 1, calm, true))
			remaining := r.Pending[0]
			// step serializes the retained record between readings, including
			// the controller-restart case where no monitor scan ran first.
			returned := gap + 1
			silent(t, step(t, &r, returned, reading(0, 5000), true))
			if !r.Held() || r.Episode.Started != old ||
				!r.Episode.Calm.Equal(start.Add(time.Duration(returned)*time.Minute)) ||
				len(r.Pending) != 0 || len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0] != remaining {
				t.Fatal("quiet gap did not renew calm and suppress stale pressure without changing the episode", r)
			}
			silent(t, step(t, &r, returned+2, reading(0, 5000), true))
			want(t, step(t, &r, returned+3, reading(0, 5000), true), "recovered")
			if r.Held() || r.Episode != nil || len(r.Pending) != 2 {
				t.Fatal("fresh calm did not recover the retained recipients", r)
			}
		})
	}
}

func TestElapsedQuietGapBreaksStallWithoutMonitorScan(t *testing.T) {
	var r Record
	stall := reading(60, 5000) // not short of memory; stall counts only when lasting.
	silent(t, step(t, &r, 0, stall, true))
	// Exactly QuietAfter, without GoQuiet, must not count as lasting.
	silent(t, step(t, &r, 5, stall, true))
	if r.Held() || r.Episode != nil || !r.Stalling.Equal(start.Add(5*time.Minute)) {
		t.Fatal("stale stall made the first returning report lasting", r)
	}
	silent(t, step(t, &r, 9, stall, true)) // gap just below QuietAfter remains continuous.
	want(t, step(t, &r, 10, stall, true), "very short of memory", "kept stalling for 5 minutes")
	if !r.Held() || r.State != Worse {
		t.Fatal("fresh continuing stall did not start an episode", r)
	}
}

func TestElapsedQuietGapSuppressesPressureWithoutMonitorScan(t *testing.T) {
	var r Record
	worse := reading(50, 300)
	step(t, &r, 0, worse, true)
	var finish, hold Ask
	for _, ask := range r.Pending {
		if ask.ChatID == team[0].Target {
			finish = ask
		} else {
			hold = ask
		}
	}
	if finish.ID == "" || hold.ID == "" {
		t.Fatal(r.Pending)
	}
	// A restart can miss the quiet scan. The first returning report is
	// healthy: neither old request is appropriate, but the original IDs
	// remain available to reconcile delayed answers.
	silent(t, step(t, &r, 5, reading(0, 5000), true))
	if len(r.Pending) != 0 || len(r.Episode.Suppressed) != 2 {
		t.Fatal("stale pressure replayed on a healthy returning report", r)
	}
	// Tight is sufficient to restore the hold but not the stronger finish.
	silent(t, step(t, &r, 6, reading(20, 2000), true))
	if len(r.Pending) != 1 || r.Pending[0] != hold || len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0] != finish {
		t.Fatal("renewed pressure did not restore only the applicable order", r)
	}
	worse.Answers = []Answer{{ID: hold.ID, Told: true}}
	silent(t, step(t, &r, 7, worse, true))
	if len(r.Pending) != 1 || r.Pending[0] != finish || len(r.Episode.Suppressed) != 0 || r.Episode.Told != 1 {
		t.Fatal("renewed worse pressure lost original finish identity or late hold answer", r)
	}
}

func TestFinishOrderSuppressedWhenBiggestUserChanges(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		for _, unclaimed := range []bool{false, true} {
			t.Run(fmt.Sprintf("quiet=%t/unclaimed=%t", quiet, unclaimed), func(t *testing.T) {
				var r Record
				worse := reading(50, 300)
				step(t, &r, 0, worse, true)
				var finish, hold Ask
				for _, ask := range r.Pending {
					if ask.ChatID == team[0].Target {
						finish = ask
					} else {
						hold = ask
					}
				}
				if finish.ID == "" || hold.ID == "" {
					t.Fatal(r.Pending)
				}
				changed := reading(50, 300)
				if unclaimed {
					changed.Reading.Users[0].ChatID, changed.Reading.Users[0].ChatKind = "", ""
				} else {
					changed.Reading.Users[0].ChatID, changed.Reading.Users[0].ChatKind = team[1].Target, team[1].Kind
				}
				if quiet {
					r.GoQuiet(start.Add(5 * time.Minute))
				}
				notices := step(t, &r, 6, changed, true)
				if quiet {
					want(t, notices, "is back")
				} else {
					silent(t, notices)
				}
				if len(r.Pending) != 1 || r.Pending[0] != hold ||
					len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0] != finish ||
					r.Episode.Finish.WorkerID != team[0].WorkerID {
					t.Fatal("stale or replacement finish order after quiet", r)
				}
				// Restoring the original biggest chat can resume its original
				// order; a subsequent change must suppress even the pending one.
				worse.Answers = []Answer{{ID: hold.ID, Told: true}}
				silent(t, step(t, &r, 7, worse, true))
				if len(r.Pending) != 1 || r.Pending[0] != finish || len(r.Episode.Suppressed) != 0 {
					t.Fatal("original finish was not restored", r)
				}
				silent(t, step(t, &r, 8, changed, true))
				if len(r.Pending) != 0 || len(r.Episode.Suppressed) != 1 || r.Episode.Suppressed[0] != finish {
					t.Fatal("pending obsolete finish was not withheld", r)
				}
				changed.Answers = []Answer{{ID: finish.ID, Told: true}}
				silent(t, step(t, &r, 9, changed, true))
				if len(r.Pending) != 0 || len(r.Episode.Suppressed) != 0 || r.Episode.Told != 2 {
					t.Fatal("late original answer was not reconciled", r)
				}
				silent(t, step(t, &r, 10, reading(0, 5000), true))
				notices = step(t, &r, 13, reading(0, 5000), true)
				if len(notices) != 2 || notices[0].WorkerID != team[0].WorkerID || r.Episode != nil ||
					len(r.Pending) != 1 || r.Pending[0].ChatID != team[1].Target ||
					!strings.Contains(r.Pending[0].Text, "recovered") {
					t.Fatal("original finish recipient or remaining hold recovery lost", notices, r)
				}
			})
		}
	}
}

func TestFinishStepWithoutEligibleBiggestSurvivesInterruption(t *testing.T) {
	for _, interruption := range []string{"steps-off", "quiet", "stop", "unobserved-gap"} {
		t.Run(interruption, func(t *testing.T) {
			var r Record
			unclaimed := reading(50, 300)
			unclaimed.Reading.Users[0].ChatKind, unclaimed.Reading.Users[0].ChatID = "", ""
			want(t, step(t, &r, 0, unclaimed, true), "cannot ask it to stop")
			if !r.Episode.FinishStepped || r.Episode.Finish != nil || len(r.Pending) != 2 {
				t.Fatal("enabled but inapplicable finish step was not retained", r)
			}
			first, second := r.Pending[0], r.Pending[1]
			started := r.Episode.Started
			switch interruption {
			case "steps-off":
				silent(t, step(t, &r, 1, unclaimed, false))
			case "quiet":
				r.GoQuiet(start.Add(5 * time.Minute))
			case "stop":
				bye := reading(0, 5000)
				bye.Stopping = true
				silent(t, step(t, &r, 1, bye, true))
			}
			// The helper returns with a different, now eligible biggest user
			// and a late acknowledgement of one original hold.
			changed := reading(50, 300)
			changed.Reading.Users[0].ChatKind, changed.Reading.Users[0].ChatID = team[1].Kind, team[1].Target
			changed.Answers = []Answer{{ID: first.ID, Told: true}}
			notices := step(t, &r, 6, changed, true)
			if interruption == "quiet" {
				want(t, notices, "is back")
			} else {
				silent(t, notices)
			}
			if !r.Held() || r.State != Worse || r.Episode.Started != started ||
				!r.Episode.FinishStepped || r.Episode.Finish != nil || r.Episode.Told != 1 ||
				len(r.Pending) != 1 || r.Pending[0] != second || len(r.Episode.Suppressed) != 0 {
				t.Fatal("resumed episode repeated the enabled finish step or changed original hold", r)
			}
			silent(t, step(t, &r, 7, changed, true))
			if r.Episode.Told != 1 || len(r.Pending) != 1 || r.Pending[0] != second {
				t.Fatal("duplicate late answer or replacement hold", r)
			}
			silent(t, step(t, &r, 8, reading(0, 5000), true))
			want(t, step(t, &r, 11, reading(0, 5000), true), "recovered", "1 request")
			if r.Episode != nil || r.Held() || len(r.Pending) != 2 {
				t.Fatal("recovery of original hold recipients lost", r)
			}
			for i, ask := range r.Pending {
				if ask.ChatID != team[i].Target || ask.ID == first.ID || ask.ID == second.ID ||
					!strings.Contains(ask.Text, "recovered") {
					t.Fatal("wrong recovery request", ask)
				}
			}
		})
	}
}

func TestPendingFinishSuppressedWhenPressureImproves(t *testing.T) {
	for _, level := range []struct {
		name   string
		report Report
	}{
		{"tight", reading(20, 2000)},
		{"ok", reading(0, 5000)},
	} {
		t.Run(level.name, func(t *testing.T) {
			var r Record
			worse := reading(60, 300)
			step(t, &r, 0, worse, true)
			var finish Ask
			for _, ask := range r.Pending {
				if strings.Contains(ask.Text, "finish it soon") {
					finish = ask
				}
			}
			if finish.ID == "" {
				t.Fatal("missing finish request", r)
			}
			step(t, &r, 1, level.report, true)
			if slices.Contains(r.Pending, finish) || !slices.Contains(r.Episode.Suppressed, finish) {
				t.Fatal("improved pressure still sends finish or loses original identity", r)
			}
			step(t, &r, 2, worse, true)
			if !slices.Contains(r.Pending, finish) || slices.Contains(r.Episode.Suppressed, finish) {
				t.Fatal("renewed Worse did not restore original finish exactly", r)
			}
		})
	}
}
