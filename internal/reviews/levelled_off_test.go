package reviews

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestLevelledOffRule(t *testing.T) {
	type round struct {
		channel, head, findings string
		change                  func(*RunInput)
	}
	// Each finding is severity:disposition.
	quiet := func(channel, head string) round {
		return round{channel: channel, head: head, findings: "medium:accepted info:accepted"}
	}
	quietThree := []round{quiet("cli", "a"), quiet("cli", "b"), quiet("cli", "b")}
	loud := round{channel: "hosted", head: "b", findings: "high:accepted"}
	replaceLast := func(last round) []round { return []round{quietThree[0], quietThree[1], last} }
	for name, test := range map[string]struct {
		rounds  []round
		lines   int64
		fail    bool
		average float64
		want    bool // the CLI channel
		hosted  bool
	}{
		"three quiet rounds":                   {rounds: quietThree, lines: 999, average: 3, want: true},
		"only the last three":                  {rounds: append([]round{{channel: "cli", head: "c", findings: "high:accepted"}}, quietThree...), average: 3, want: true},
		"clean rounds":                         {rounds: []round{{channel: "cli", head: "a"}, {channel: "cli", head: "a"}, {channel: "cli", head: "a"}}, want: true},
		"average of exactly five":              {rounds: replaceLast(round{channel: "cli", head: "b", findings: strings.Repeat("low:accepted ", 4) + "info:accepted"}), average: 5, want: true},
		"routed major":                         {rounds: replaceLast(round{channel: "cli", head: "b", findings: "high:routed"}), average: 2, want: true},
		"rejected major":                       {rounds: replaceLast(round{channel: "cli", head: "b", findings: "high:rejected"}), average: 2, want: true},
		"subagent round ignored":               {rounds: append(append([]round{}, quietThree...), round{channel: "subagent", head: "b", findings: "high:accepted"}), average: 3, want: true},
		"the other channel still finds majors": {rounds: append([]round{quietThree[0], loud, quietThree[1], loud}, quietThree[2]), lines: 999, average: 3, want: true},
		"quiet only across both channels":      {rounds: []round{quiet("hosted", "a"), quiet("cli", "b"), quiet("hosted", "b"), quiet("cli", "b")}},
		"both channels":                        {rounds: append([]round{quiet("hosted", "a"), quiet("hosted", "b"), {channel: "hosted", head: "b"}}, quietThree...), average: 3, want: true, hosted: true},
		"two rounds":                           {rounds: quietThree[:2]},
		"a major":                              {rounds: replaceLast(round{channel: "cli", head: "b", findings: "high:accepted"})},
		"a stored critical":                    {rounds: replaceLast(round{channel: "cli", head: "b", findings: "critical:accepted"})},
		"a deferred major":                     {rounds: replaceLast(round{channel: "cli", head: "b", findings: "high:deferred"})},
		"average above five":                   {rounds: replaceLast(round{channel: "cli", head: "b", findings: strings.Repeat("low:accepted ", 5)})},
		"unknown severity":                     {rounds: replaceLast(round{channel: "cli", head: "b", findings: "unknown:accepted"})},
		"undecided":                            {rounds: replaceLast(round{channel: "cli", head: "b", findings: "info:unadjudicated", change: func(r *RunInput) { r.Finalized = false }})},
		"missing finding text":                 {rounds: replaceLast(round{channel: "cli", head: "b", findings: "info:accepted", change: func(r *RunInput) { r.Found, r.Complete = 2, false }})},
		"big change between":                   {rounds: quietThree, lines: 1000},
		"change size not known":                {rounds: quietThree, fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTemplateAPIFixture(t)
			p := samplePull(1, "Levelled off")
			p.Runs, p.Attempts = nil, nil
			for i, r := range test.rounds {
				run := RunInput{SourceRunID: fmt.Sprintf("round-%d", i), Channel: r.channel, HeadSHA: strings.Repeat(r.head, 40), Scope: "Retained source", Outcome: "completed", Attributable: true, Complete: true, Finalized: true,
					StartedAt: fmt.Sprintf("2026-01-01T0%d:00:00Z", i), FinishedAt: fmt.Sprintf("2026-01-01T0%d:01:00Z", i), Findings: []Finding{}}
				for j, spec := range strings.Fields(r.findings) {
					severity, disposition, _ := strings.Cut(spec, ":")
					run.Findings = append(run.Findings, Finding{SourceFindingID: fmt.Sprintf("finding-%d-%d", i, j), Title: "Finding", Detail: "Detail", Severity: severity, Disposition: disposition})
					run.Found++
					switch disposition {
					case "accepted":
						run.Accepted++
					case "routed":
						run.Routed++
					}
				}
				if r.change != nil {
					r.change(&run)
				}
				p.Runs = append(p.Runs, run)
			}
			f.observe(t, reviewRequest(0, []PullInput{p}), "levelled-off")
			calls := 0
			mux := http.NewServeMux()
			Register(mux, f.store, Readers{ChangedLines: func(_ context.Context, project, from, to string) (int64, error) {
				calls++
				if project != f.project || from != strings.Repeat("a", 40) || to != strings.Repeat("b", 40) {
					t.Fatal("wrong comparison", project, from, to)
				}
				if test.fail {
					return 0, errors.New("unavailable")
				}
				return test.lines, nil
			}})
			f.mux = mux
			var got PullResponse
			nativeRead(t, f, "/pulls/1?include_merge_status=true", &got)
			channels := got.Pull.LevelledOff
			if (channels != nil) != (test.want || test.hosted) {
				t.Fatalf("got %+v, want %v", channels, test.want)
			}
			if channels == nil {
				channels = &LevelledOffChannels{}
			}
			if (channels.CLI != nil) != test.want || test.want && (channels.CLI.Rounds != 3 || channels.CLI.AverageScore != test.average) {
				t.Fatalf("CLI: got %+v, want %v average %v", channels.CLI, test.want, test.average)
			}
			if (channels.Hosted != nil) != test.hosted || test.hosted && channels.Hosted.AverageScore != 2 {
				t.Fatalf("Hosted: got %+v, want %v average 2", channels.Hosted, test.hosted)
			}
			if !test.want && test.lines == 0 && !test.fail && calls != 0 {
				t.Fatal("asked GitHub when the stored rounds already failed the rule")
			}
			calls = 0
			nativeRead(t, f, "/pulls/1", &got)
			if calls != 0 {
				t.Fatal("the plain read asked GitHub")
			}
		})
	}
}
