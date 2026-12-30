package reviewruntime

import (
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCompareReplayStopsOnlyForLosses(t *testing.T) {
	finding := func(key, at, severity string) ReplayFinding {
		return ReplayFinding{Key: key, At: at, Severity: severity, Text: key}
	}
	hosted := func(edit func(*ReplayOutcome)) ReplayOutcome {
		o := ReplayOutcome{Capture: "c", Attempt: "a", Channel: replayHosted, Proven: true, State: "capture_recorded", Findings: []ReplayFinding{finding("one", "x:1", "high"), finding("two", "x:2", "low")}}
		if edit != nil {
			edit(&o)
		}
		return o
	}
	allowance := func(proven bool, state, until string) ReplayOutcome {
		return ReplayOutcome{Capture: "c", Attempt: "a", Channel: replayAllowance, Proven: proven, State: state, Until: until}
	}
	for name, test := range map[string]struct {
		before, after     ReplayOutcome
		want              string
		improved, changed int
	}{
		"same":             {before: hosted(nil), after: hosted(nil)},
		"crash":            {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Proven, o.State, o.Findings = false, "decoder_panic", nil }), want: "decoder_panic"},
		"unread":           {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Proven, o.State, o.Findings = false, "invalid_actionable_count", nil }), want: "unread"},
		"finding lost":     {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Findings = o.Findings[:1] }), want: "findings_lost"},
		"finding swapped":  {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Findings[1] = finding("three", "y:9", "low") }), want: "findings_lost"},
		"key rewritten":    {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Findings[1] = finding("three", "x:2", "low") }), changed: 1},
		"severity lost":    {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Findings[0].Severity = "unknown" }), want: "severity_lost"},
		"early import":     {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Short = true }), want: "import_early"},
		"less coverage":    {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Limits = 1 }), want: "coverage_reduced"},
		"finding gained":   {before: hosted(nil), after: hosted(func(o *ReplayOutcome) { o.Findings = append(o.Findings, finding("three", "y:9", "low")) }), improved: 1},
		"now read":         {before: hosted(func(o *ReplayOutcome) { o.Proven, o.State, o.Findings = false, "refused:x", nil }), after: hosted(nil), improved: 1},
		"progress unread":  {before: hosted(func(o *ReplayOutcome) { o.Proven, o.Processing = false, true }), after: hosted(func(o *ReplayOutcome) { o.Proven = false }), want: "progress_unread"},
		"allowance unread": {before: allowance(true, "available", ""), after: allowance(false, "allowance_not_proven", ""), want: "unread"},
		"shorter cooldown": {before: allowance(true, "cooldown", "2026-12-22T02:00:00Z"), after: allowance(true, "cooldown", "2026-12-22T01:00:00Z"), want: "allowance_changed"},
		"invented reply":   {before: allowance(false, "allowance_not_proven", ""), after: allowance(true, "available", ""), want: "allowance_unexpected"},
		"new wording read": {before: allowance(false, "allowance_reply_unsupported", ""), after: allowance(true, "available", ""), improved: 1},
	} {
		t.Run(name, func(t *testing.T) {
			got := CompareReplay([]ReplayOutcome{test.before}, []ReplayOutcome{test.after})
			kind := ""
			if len(got.Regressions) == 1 {
				kind = got.Regressions[0].Kind
			}
			if kind != test.want || len(got.Regressions) > 1 || got.Compared != 1 && kind != "decoder_panic" || got.Improved != test.improved || got.Changed != test.changed {
				t.Fatalf("%+v", got)
			}
		})
	}
	// Raw text and its later proper reading share CodeRabbit's fingerprint, so
	// they are one finding even when only one of them states a place.
	raw, read := finding("raw", ":0", "low"), finding("read", "x:9", "low")
	raw.Mark, read.Mark = "m", "m"
	if pairs, lost := replayPairs([]ReplayFinding{raw}, []ReplayFinding{finding("other", ":0", "low"), read}); len(lost) != 0 || pairs[0][1].Key != "read" {
		t.Fatal("the proper reading did not replace the raw text", pairs, lost)
	}
	// A review imported since the last results is held to what was imported.
	lost := hosted(func(o *ReplayOutcome) { o.Capture, o.Imported, o.Differs = "new", true, true })
	if got := CompareReplay([]ReplayOutcome{hosted(nil)}, []ReplayOutcome{lost}); len(got.Regressions) != 1 || got.Regressions[0].Kind != "import_lost" {
		t.Fatalf("%+v", got)
	}
	if got := CompareReplay(nil, []ReplayOutcome{lost}); len(got.Regressions) != 0 {
		t.Fatalf("a first baseline has nothing to lose: %+v", got)
	}
}

// Replaying a finished review from its retained captures reads what the live
// import recorded, and writes nothing.
func TestReplayRetainedReadsWhatWasImported(t *testing.T) {
	raw, err := os.ReadFile("testdata/replay/repeated-architecture-severity.json")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		f, provider := replayRecordingFixture(t)
		runRecordingOn(t, f, provider, raw)
		rows := func() (n int) {
			if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM review_hosted_observations)+(SELECT count(*) FROM review_execution_evidence)+(SELECT count(*) FROM review_activity_evidence)`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := rows()
		report, err := ReplayRetained(t.Context(), f.store.DB(), f.engine, f.hostedCaptures, nil, time.Now().Add(-24*time.Hour), 2)
		if err != nil || report.Missing+report.Skipped+report.Unavailable != 0 {
			t.Fatalf("%+v %v", report, err)
		}
		if after := rows(); after != before {
			t.Fatal("the replay wrote to the journal", before, after)
		}
		imported := slices.IndexFunc(report.Outcomes, func(o ReplayOutcome) bool { return o.Imported })
		if imported < 0 || report.Outcomes[imported].Differs || len(report.Outcomes[imported].Findings) != 3 {
			t.Fatalf("%+v", report.Outcomes)
		}
		allowance := slices.IndexFunc(report.Outcomes, func(o ReplayOutcome) bool { return o.Channel == replayAllowance })
		if allowance < 0 || !report.Outcomes[allowance].Proven {
			t.Fatalf("%+v", report.Outcomes)
		}
		// Running out of time must cost in-between polls, not how a review ended.
		items, err := replayItems(t.Context(), f.store.DB(), time.Now().Add(-24*time.Hour), true, false)
		if err != nil {
			t.Fatal(err)
		}
		polls := slices.IndexFunc(items, func(i replayItem) bool { return i.poll })
		if polls < 1 {
			t.Fatalf("the recording has no in-between poll: %+v", items)
		}
		for i, item := range items {
			if item.poll != (i >= polls) || item.poll && (item.channel == replayAllowance || item.imported == item.ref.SHA256) {
				t.Fatalf("capture %d is out of order: %+v", i, item)
			}
		}
		// Result files stay on the host for the next deploy: no review text.
		text, _ := json.Marshal(report.Outcomes)
		var recording replayRecording
		if err := json.Unmarshal(raw, &recording); err != nil {
			t.Fatal(err)
		}
		for _, finding := range recording.Expect.Findings {
			for _, private := range []string{finding.Title, finding.Path} {
				if private != "" && strings.Contains(string(text), private) {
					t.Fatal("the results carry review text")
				}
			}
		}
		if old, err := ReplayRetained(t.Context(), f.store.DB(), f.engine, f.hostedCaptures, nil, time.Now().Add(time.Second), 1); err != nil || len(old.Outcomes) != 0 {
			t.Fatalf("the window was ignored: %+v %v", old, err)
		}
	})
}

func TestReplayPairsReserveFingerprintsBeforePositions(t *testing.T) {
	before := []ReplayFinding{{Key: "old", At: "here"}, {Key: "raw", Mark: "same", At: "elsewhere", Severity: "high"}}
	moved := ReplayFinding{Key: "parsed", Mark: "same", At: "here", Severity: "high"}
	reworded := ReplayFinding{Key: "new", At: "here"}
	for _, after := range [][]ReplayFinding{{moved, reworded}, {reworded, moved}} {
		pairs, lost := replayPairs(before, after)
		if len(lost) != 0 || len(pairs) != 2 || replaySeverityLost(pairs) != 0 {
			t.Fatalf("position consumed a fingerprint: pairs %v, lost %v", pairs, lost)
		}
	}
}

func TestReplayEndsUseInstantsAndObservationOrder(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE review_execution_evidence(project_id,attempt_id,body_json);
	CREATE TABLE review_hosted_observations(project_id,attempt_id,capture_sha256,capture_bytes,body_json,position);`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, delta := range []time.Duration{0, time.Millisecond, time.Millisecond} {
		_, err := db.Exec(`INSERT INTO review_hosted_observations VALUES('p','a',?,1,json_object('input',json_object('observed_at',?)),?)`,
			strings.Repeat([]string{"c", "b", "a"}[i], 64), base.Add(delta).Format(time.RFC3339Nano), i+1)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, delta := range []time.Duration{0, time.Millisecond} {
		if _, err := db.Exec(`INSERT INTO review_execution_evidence VALUES('p',?,json_object('capture',json_object('finished_at',?)))`,
			[]string{"early", "late"}[i], base.Add(delta).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	cli, err := replayItems(t.Context(), db, base.Add(time.Nanosecond), false, true)
	if err != nil || len(cli) != 1 || cli[0].attempt != "late" {
		t.Fatalf("CLI cutoff: %v, err %v", cli, err)
	}
	for i, delta := range []time.Duration{0, time.Nanosecond} {
		items, err := replayItems(t.Context(), db, base.Add(delta), true, false)
		if err != nil || len(items) != 3-i {
			t.Fatalf("at %s: %d items, err %v", delta, len(items), err)
		}
		for j, item := range items {
			if item.poll != (j > 0) || item.ref.SHA256 != strings.Repeat([]string{"a", "b", "c"}[j], 64) {
				t.Fatalf("item %d was %v", j, item)
			}
		}
	}
}
