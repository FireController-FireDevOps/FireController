package reviewprovider

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func readArchitectureFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// FireController #170 (12 Dec 2026): CodeRabbit finished a full review and
// published only its standing summary, whose status line points at four
// architecture findings. The run proves itself and keeps those findings.
func TestStandingSummaryKeepsArchitectureFindings(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-standing-architecture-170.md")
	zero, ok := parseStandingZero(body)
	if !ok || zero.HeadSHA != "9b4959fe559af0dc8d95143a83e382b1a25ed0af" || len(zero.Architecture) != 4 {
		t.Fatal(ok, zero.HeadSHA, len(zero.Architecture))
	}
	want := []string{"Major", "Minor", "Minor", "Minor"}
	for i, item := range zero.Architecture {
		if item.Severity != want[i] || !strings.HasPrefix(item.Text, []string{"security · observed: A valid browser session", "security · observed: Keeping the source cookie", "security · observed: Without Web Locks", "reliability · observed: Compatibility is still one-way"}[i]) {
			t.Fatal(i, item)
		}
	}
	// The status line claims findings; an empty list cannot prove the run.
	empty := strings.Replace(body, "**Architecture findings**", "**Other notes**", 1)
	if _, ok := parseStandingZero(empty); ok {
		t.Fatal("architecture status accepted without its findings")
	}
	// An unreadable item fails closed instead of disappearing.
	broken := strings.Replace(body, "- **Minor · security · observed:** Keeping", "- **Unknown:** Keeping", 1)
	if _, ok := parseStandingZero(broken); ok {
		t.Fatal("unreadable architecture finding accepted")
	}
}

func TestStandingArchitectureFindingsImportWithoutPath(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-standing-architecture-170.md")
	zero, ok := parseStandingZero(body)
	if !ok {
		t.Fatal("fixture")
	}
	result := HostedFindingInventory{Complete: true, Findings: []HostedFinding{}}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	for _, item := range zero.Architecture {
		d.recordArchitecture(item, 0, 7650471133)
	}
	if !result.Complete || len(result.Findings) != 4 {
		t.Fatal(result)
	}
	f := result.Findings[0]
	if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.Severity != "high" || f.SourceKey != "hosted-summary:7650471133:"+f.Fingerprint || !strings.HasPrefix(f.Title, "Architecture: security · observed: A valid browser session") || !strings.Contains(f.Detail, "24-hour") {
		t.Fatal(f)
	}
}

// The same section inside a review body was dropped before: #170's 13:06
// review imported 2 inline findings and silently lost its architecture row.
func TestReviewBodyArchitectureRowsImport(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-review-architecture-170.md")
	rows, ok := architectureRows(body)
	if !ok || len(rows) != 1 || rows[0].Severity != "Trivial" || !strings.HasPrefix(rows[0].Text, "Project response compatibility is one-way.") {
		t.Fatal(ok, rows)
	}
	result := HostedFindingInventory{Complete: true, Findings: []HostedFinding{}}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	d.architecture(HostedReview{ID: 6312985215, Body: body})
	if !result.Complete || len(result.Findings) != 1 || result.Findings[0].SourceKey != "hosted-review:6312985215:architecture:"+result.Findings[0].Fingerprint || result.Findings[0].Severity != "info" {
		t.Fatal(result)
	}
	// A declared count that disagrees with its rows blocks the import.
	if _, ok := architectureRows(strings.Replace(body, "### Architecture review (1)", "### Architecture review (2)", 1)); ok {
		t.Fatal("count mismatch accepted")
	}
	if rows, ok := architectureRows("**2 actionable comments inline**"); !ok || len(rows) != 0 {
		t.Fatal("a review without architecture rows")
	}
}

// FireController #223 (21 Dec 2026): the plain list under a heading the reader
// did not know lost all three findings, with nothing holding the merge.
func TestReviewBodyArchitectureBulletsImport(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-review-architecture-bullets-223.md")
	result := HostedFindingInventory{Complete: true, Findings: []HostedFinding{}}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	d.architecture(HostedReview{ID: 6330000223, Body: body})
	if !result.Complete || len(result.Findings) != 3 {
		t.Fatal(result.Reason, len(result.Findings))
	}
	for i, start := range []string{"Managed skill installation delegates", "The marketplace builder hands", "Account-plugin preparation transfers"} {
		if f := result.Findings[i]; f.Kind != "architecture" || f.Severity != "low" || f.Path != "" || !strings.HasPrefix(f.Detail, start) {
			t.Fatal(i, f)
		}
	}
	// A list that cannot be read in full is refused, never shortened.
	for name, edit := range map[string][2]string{
		"count":            {"findings (3)", "findings (4)"},
		"unknown severity": {"- **Minor** — The", "- **Notable** — The"},
		"second line":      {"\n- **Minor** — The", "\nMore about it.\n- **Minor** — The"},
		"quoted row":       {"\n- **Minor** — The", "\n> - **Minor** — The"},
		"two lists":        {"### 💬 Code review", "### Architecture findings (1)\n\n- **Major** — Another."},
	} {
		edited := strings.Replace(body, edit[0], edit[1], 1)
		if rows, ok := architectureRows(edited); edited == body || ok {
			t.Error(name, len(rows))
		}
	}
	// A comment between rows does not end the list.
	if rows, ok := architectureRows(strings.Replace(body, "\n- **Minor** — The", "\n<!-- row -->\n- **Minor** — The", 1)); !ok || len(rows) != 3 {
		t.Error("comment between rows", ok, len(rows))
	}
	// The same heading quoted in a finding's code is not a list.
	quoted := "**Actionable comments posted (1)**\n\n```\n### 🏛️ Architecture findings (3)\n```\n"
	if rows, ok := architectureRows(quoted); !ok || len(rows) != 0 {
		t.Error("quoted heading", ok, len(rows))
	}
}

// A visible row that states a severity and is in no finding holds the merge,
// whatever its heading says, and rows that were read never hide another gap.
func TestUnreadSeverityRowsHoldTheMerge(t *testing.T) {
	base := readArchitectureFixture(t, "coderabbit-review-outside-only-162.md")
	const outside = "### Outside the diff (2)"
	rows := "- **Critical** — One breaks.\n- **Minor** — Two breaks.\n\n"
	group := "#### New section\n\n<details>\n<summary>&nbsp;&nbsp;<sub><picture><img alt=\"New kind\" src=\"x.svg\" /></picture></sub> · 2</summary>\n\n<p>First unread.</p>\n<p>Second unread.</p>\n\n</details>\n\n"
	for name, tc := range map[string]struct {
		section string
		found   int
		held    bool
	}{
		"nothing added":          {"", 2, false},
		"rows read":              {"### 🏛️ Architecture findings (2)\n\n" + rows, 4, false},
		"heading without count":  {"### 🏛️ Architecture findings\n\n" + rows, 2, true},
		"heading renamed":        {"### Design notes (2)\n\n" + rows, 2, true},
		"no heading":             {rows, 2, true},
		"inside a block":         {"<details>\n<summary>🏛️ Architecture findings (2)</summary>\n\n" + rows + "</details>\n\n", 2, true},
		"numbered rows":          {"### Design\n\n" + strings.ReplaceAll(rows, "- **", "1. **"), 2, true},
		"quoted rows":            {"> - **Critical** — One breaks.\n\n", 2, true},
		"rows in code":           {"```\n" + rows + "```\n\n", 2, false},
		"read, a group is not":   {"### 🏛️ Architecture findings (2)\n\n" + rows + group, 4, true},
		"one read, a group left": {"### 🏛️ Architecture findings (1)\n\n- **Critical** — One breaks.\n\n" + group, 3, true},
	} {
		got := hostedReviewInventory(t, strings.Replace(base, outside, tc.section+outside, 1), "")
		if len(got.Findings) != tc.found || hostedReviewHeld(got) != tc.held {
			t.Errorf("%s: %d findings, held %v: %v", name, len(got.Findings), hostedReviewHeld(got), got.CoverageLimits)
		}
	}
	// A finding's own list of severities is its text.
	own := strings.Replace(base, "<div>Decode the diagnostic stream.", "\n- **Major** — the log line\n\n<div>Decode the diagnostic stream.", 1)
	if got := hostedReviewInventory(t, own, ""); own == base || hostedReviewHeld(got) {
		t.Error("a finding's own row held the merge", got.CoverageLimits)
	}
}

func TestUnreadSeverityRowsConservativelyCountsRepeatedText(t *testing.T) {
	const row = "- **Minor** — Example note."
	finding := HostedFinding{ReviewID: 1, Title: "Example note.", Detail: "Example note.\n\n" + row}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"one occurrence", row, 0},
		{"repeat ambiguous", row + "\n\n" + row, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := findingDecoder{inventory: &HostedFindingInventory{Findings: []HostedFinding{finding}}}
			publication := HostedPublication{Batches: []HostedReview{{ID: 1, Body: tc.body}}}
			if got := d.unreadSeverityRows(publication); got != tc.want {
				t.Fatalf("unread rows = %d, want %d", got, tc.want)
			}
		})
	}
}

// FireController #166 (12 Dec 2026): a review with three architecture rows
// and no inline findings has no inline count line; its inline count is zero.
func TestArchitectureOnlyReviewCountsNoInlineFindings(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-review-architecture-only-166.md")
	rows, ok := architectureRows(body)
	if !bodyOnlyReview(body) || !ok || len(rows) != 3 {
		t.Fatal(ok, len(rows))
	}
	if bodyOnlyReview(readArchitectureFixture(t, "coderabbit-review-architecture-170.md")) {
		t.Fatal("a review with inline findings counted as architecture only")
	}
	result := HostedFindingInventory{Complete: true, Findings: []HostedFinding{}}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	d.summary(HostedReview{ID: 6313213312, Body: body}, true)
	d.architecture(HostedReview{ID: 6313213312, Body: body})
	if !result.Complete || len(result.Findings) != 3 {
		t.Fatal(result.Reason, len(result.Findings))
	}
}

// The whole #166 publication, as collected: trigger, then a review with
// only architecture rows and no inline comments, attributes and imports.
func TestArchitectureOnlyPublicationImports(t *testing.T) {
	trigger := time.Date(2026, 12, 12, 13, 45, 36, 0, time.UTC)
	submitted := time.Date(2026, 12, 12, 13, 56, 25, 0, time.UTC)
	poster := Author{ID: 5009589, Login: "benhook1013", Kind: "User"}
	bot := Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_d010613d595147ba6d21b3ae837a02dd", AttemptID: "review_attempt_0623bc9e835917b84471f6ad97e1a9a0", HeadSHA: "ef69bb41f68744aebd5e80bba577dc542c3b42e7"}
	body, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := HostedPublicationSnapshot{Complete: true, ObservedAt: submitted.Add(time.Hour),
		IssueComments:  []IssueComment{{ID: 7652663886, Body: body, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
		Reviews:        []HostedReview{{ID: 6313213312, Body: readArchitectureFixture(t, "coderabbit-review-architecture-only-166.md"), State: "commented", HeadSHA: intent.HeadSHA, Author: bot, SubmittedAt: submitted}},
		ReviewComments: []ReviewComment{}}
	got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != 3 || got.Findings[0].Kind != "architecture" {
		t.Fatal(err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
	}
}

// FireController #165 (12 Dec 2026): a full review that found nothing new
// finished with a standing summary that has no Merge Risk section and no
// status line, only its architecture section. It settles as a clean run;
// the same summary mid-run does not.
func TestArchitectureOnlyStandingSummarySettles(t *testing.T) {
	trigger := time.Date(2026, 12, 12, 13, 51, 30, 0, time.UTC)
	finished := time.Date(2026, 12, 12, 13, 58, 57, 0, time.UTC)
	poster := Author{ID: 5009589, Login: "benhook1013", Kind: "User"}
	bot := Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_4fab42e6927e9bbae4b4f4ab1db95297", AttemptID: "review_attempt_a88d1d93414c96a2a391fdd36c3dbf75", HeadSHA: "073c99a85c7d68e6bc2c50394f5b29088e588127"}
	body, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(summary string, observed time.Time) HostedPublicationSnapshot {
		return HostedPublicationSnapshot{Complete: true, ObservedAt: observed,
			IssueComments: []IssueComment{
				{ID: 7619182799, Body: readArchitectureFixture(t, summary), Author: bot, CreatedAt: time.Date(2026, 12, 11, 11, 39, 20, 0, time.UTC), UpdatedAt: finished},
				{ID: 7652750091, Body: body, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
			Reviews: []HostedReview{}, ReviewComments: []ReviewComment{}}
	}
	got, err := ExtractHostedFindings(snapshot("coderabbit-standing-architecture-only-165.md", finished.Add(standingSettle)), intent, poster, bot, trigger)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || got.Publication.StandingZero == nil || got.Publication.StandingZero.ProviderRunID != "2285959d-4a77-4023-88a9-16bff1c31bc5" || len(got.Findings) != 0 {
		t.Fatal(err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
	}
	if _, ok := parseStandingZero(readArchitectureFixture(t, "coderabbit-standing-in-progress-165.md")); ok {
		t.Fatal("in-progress summary accepted")
	}
	// A wrong head in the architecture label refuses the proof.
	wrong := strings.Replace(readArchitectureFixture(t, "coderabbit-standing-architecture-only-165.md"), "up to <code>073c9</code>", "up to <code>9b495</code>", 1)
	if _, ok := parseStandingZero(wrong); ok {
		t.Fatal("architecture label for another head accepted")
	}
	example := regexp.MustCompile(`(?m)^<summary><strong>Security architecture risk:.*$`).ReplaceAllString(readArchitectureFixture(t, "coderabbit-standing-architecture-only-165.md"), "~~~html\n$0\n~~~")
	if _, ok := architectureRiskHead(example); ok {
		t.Fatal("architecture label in an example accepted")
	}
}

// FireController #162 (12 Dec 2026): a review whose only findings sit in its
// "### Outside the diff (2)" section has no inline count line. Each item is a
// "<details open>" block with its location above its agent prompt; both
// import as outside-diff findings with their lines.
func TestOutsideTheDiffOnlyReviewImports(t *testing.T) {
	trigger := time.Date(2026, 12, 12, 15, 10, 53, 0, time.UTC)
	submitted := time.Date(2026, 12, 12, 15, 24, 15, 0, time.UTC)
	poster := Author{ID: 5009589, Login: "benhook1013", Kind: "User"}
	bot := Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_d81434926c8541300789bcd2dd327bf0", AttemptID: "review_attempt_1bd721027dbb12912cbaf6d86ef721f6", HeadSHA: "0b524183c81692bf4c2fdb6750769199a5fb29ff"}
	body, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	review := readArchitectureFixture(t, "coderabbit-review-outside-only-162.md")
	snapshot := HostedPublicationSnapshot{Complete: true, ObservedAt: submitted.Add(time.Hour),
		IssueComments:  []IssueComment{{ID: 7653982352, Body: body, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
		Reviews:        []HostedReview{{ID: 6313653033, Body: review, State: "commented", HeadSHA: intent.HeadSHA, Author: bot, SubmittedAt: submitted}},
		ReviewComments: []ReviewComment{}}
	got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != 2 {
		t.Fatal(err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
	}
	want := []struct {
		path       string
		start, end int64
	}{{"cmd/fcd/backup_schedule_test.go", 234, 234}, {"cmd/fcd/main.go", 254, 261}}
	for i, f := range got.Findings {
		if f.Kind != "outside_diff" || f.Path != want[i].path || *f.StartLine != want[i].start || *f.EndLine != want[i].end || f.Severity != "high" {
			t.Fatal(i, f.Kind, f.Path, *f.StartLine, *f.EndLine, f.Severity)
		}
	}
	// A declared count that disagrees with its items fails closed.
	short := strings.Replace(review, "### Outside the diff (2)", "### Outside the diff (3)", 1)
	snapshot.Reviews[0].Body = short
	if got, _ := ExtractHostedFindings(snapshot, intent, poster, bot, trigger); got.Complete {
		t.Fatal("a wrong outside-the-diff count was accepted")
	}
}

func TestGroupedArchitectureOnlyPublicationImports(t *testing.T) {
	badge := `<sub><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/compact-v1/minor-dark.svg" /><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/compact-v1/minor.svg" /><img width="37" height="16" alt="Minor" src="https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/compact-v1/minor.svg" /></picture></sub>`
	row := func(title, text string) string {
		return badge + " · " + title + "\n\n<dl><dd>\n\n" +
			architectureRowStart + "\n\n<!-- severity:minor -->\n\n<div>" + text +
			"</div>\n\n" + architectureRowEnd + "\n\n</dd></dl>\n\n"
	}
	body := "<!-- coderabbit-ai-generated:v1 -->\n\n" + hostedActionableLayoutMarker +
		"\n\n## Review comments\n\n" + groupedArchitectureHeading +
		"\n\n<dl><dd>\n\n<details>\n<summary>&nbsp;&nbsp;" + badge + " · 2</summary>\n\n<dl><dd>\n\n" +
		row("Check incremental output…", "Check incremental output before replacing the previous report.") +
		row("Document the ordering…", "Document the ordering of sibling records.") +
		"</dd></dl>\n\n</details>\n\n</dd></dl>\n\n---\n" +
		"\n<!-- coderabbit-review-publication v1 publication=996651c0-4aa1-4d94-b4be-5027ed7097e0 attempt=361aa421-a4b9-4173-8113-6f1e903a24a8 batch=1/1 -->\n"
	if rows, ok := architectureRows(body); !ok || len(rows) != 2 || !bodyOnlyReview(body) {
		t.Fatal("grouped body", rows, ok, bodyOnlyReview(body))
	}
	trigger := time.Date(2026, 12, 12, 13, 45, 36, 0, time.UTC)
	submitted := trigger.Add(11 * time.Minute)
	poster := Author{ID: 1, Login: "tester", Kind: "User"}
	bot := Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_d010613d595147ba6d21b3ae837a02dd", AttemptID: "review_attempt_0623bc9e835917b84471f6ad97e1a9a0", HeadSHA: "ef69bb41f68744aebd5e80bba577dc542c3b42e7"}
	triggerBody, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := HostedPublicationSnapshot{Complete: true, ObservedAt: submitted.Add(time.Hour),
		IssueComments:  []IssueComment{{ID: 11, Body: triggerBody, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
		Reviews:        []HostedReview{{ID: 22, Body: body, State: "commented", HeadSHA: intent.HeadSHA, Author: bot, SubmittedAt: submitted}},
		ReviewComments: []ReviewComment{}}
	got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != 2 {
		t.Fatalf("extract: err=%v complete=%t reason=%s publication=%s/%s findings=%d", err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
	}
	for i, want := range []string{"Check incremental output before replacing the previous report.", "Document the ordering of sibling records."} {
		f := got.Findings[i]
		if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.Severity != "low" || f.Detail != want {
			t.Fatal(i, f)
		}
	}
	t.Run("standalone-title", func(t *testing.T) {
		const detail = "Check incremental output before replacing the previous report."
		sectionStart := strings.Index(body, "\n\n<dl><dd>")
		sectionEnd := strings.Index(body, "\n\n---")
		singleton := body[:sectionStart] + "\n\n<dl><dd>\n\n<details>\n<summary>&nbsp;&nbsp;" +
			badge + " · Check incremental output…</summary>\n\n<dl><dd>\n\n" +
			architectureRowStart + "\n\n<!-- severity:minor -->\n\n<div>" + detail +
			"</div>\n\n" + architectureRowEnd + "\n\n</dd></dl>\n\n</details>\n\n</dd></dl>" + body[sectionEnd:] +
			"\n<!-- coderabbit-review-publication v1 publication=996651c0-4aa1-4d94-b4be-5027ed7097e1 attempt=361aa421-a4b9-4173-8113-6f1e903a24a8 batch=1/1 -->\n"
		snapshot.Reviews[0].Body = singleton
		got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
		if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != 1 {
			t.Fatalf("singleton extract: err=%v complete=%t reason=%s publication=%s/%s findings=%d", err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
		}
		f := got.Findings[0]
		if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.Severity != "low" || f.Detail != detail {
			t.Fatal(f)
		}
	})
	t.Run("distinct-title-buckets", func(t *testing.T) {
		// The provider uses an individual title per severity when each
		// severity contains exactly one finding. Preserve both in order.
		bucket := func(severity, title, detail string) string {
			return "<details>\n<summary>&nbsp;&nbsp;" +
				strings.Replace(badge, `alt="Minor"`, `alt="`+severity+`"`, 1) +
				" · " + title + "</summary>\n\n<dl><dd>\n\n" +
				architectureRowStart + "\n\n<!-- severity:" +
				strings.ToLower(severity) + " -->\n\n<div>" + detail +
				"</div>\n\n" + architectureRowEnd + "\n\n</dd></dl>\n\n</details>\n\n"
		}
		start := strings.Index(body, "\n\n<dl><dd>")
		end := strings.Index(body, "\n\n---")
		const first = "Check the configured comparison before reuse."
		const second = "Document ordinary qualification capacity."
		left := bucket("Minor", "Check comparison…", first)
		right := bucket("Trivial", "Document capacity…", second)
		combine := func(left, right string) string {
			return body[:start] + "\n\n<dl><dd>\n\n" + left + right + "</dd></dl>" + body[end:] +
				"\n<!-- coderabbit-review-publication v1 publication=996651c0-4aa1-4d94-b4be-5027ed7097e1 attempt=361aa421-a4b9-4173-8113-6f1e903a24a8 batch=1/1 -->\n"
		}
		snapshot.Reviews[0].Body = combine(left, right)
		got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
		if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Publication.Roots) != 0 || len(got.Findings) != 2 {
			t.Fatalf("title buckets: err=%v complete=%t reason=%s publication=%s/%s findings=%d", err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
		}
		for i, detail := range []string{first, second} {
			f := got.Findings[i]
			if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.Detail != detail || f.Severity != []string{"low", "info"}[i] {
				t.Fatal(i, f)
			}
		}
		// CodeRabbit repeats a severity across categories, as on FireMUD
		// #3552 (Major, Major, Minor title blocks, no count label).
		repeated := combine(bucket("Major", "Check comparison…", first), bucket("Major", "Document capacity…", second)+bucket("Minor", "Name the owner…", "Name the recovery owner."))
		if rows, ok := architectureRows(repeated); !ok || len(rows) != 3 || !bodyOnlyReview(repeated) ||
			rows[0].Severity != "Major" || rows[1].Text != second || rows[2].Severity != "Minor" {
			t.Fatal("repeated severity blocks were not imported in order", rows, ok)
		}
		// An inline item's Architecture context row explains that inline
		// finding; it is not one of the listed architecture rows (#3438).
		contextRow := "<details>\n<summary>&nbsp;&nbsp;Architecture context</summary>\n<dl>\n<dd>\n<br>\n\n<dl><dd>\n\n" +
			architectureRowStart + "\n\n<!-- severity:minor -->\n\n<div>Context for the inline finding.</div>\n\n" +
			architectureRowEnd + "\n\n</dd></dl>\n\n</dd>\n</dl>\n</details>\n"
		inline := "\n#### Inline Comments\n\n<dl><dd>\n\n<ol>\n<li>Inline title<!-- actionable-inline:abc -->\n\n" + contextRow + "\n</li>\n</ol>\n"
		if rows, ok := architectureRows(repeated + inline); !ok || len(rows) != 3 {
			t.Fatal("inline Architecture context row broke the listed rows", rows, ok)
		}
		// The context label may carry a badge (#3474), and may appear in a
		// review that lists no architecture finding at all (#3606).
		badged := strings.Replace(inline, "&nbsp;&nbsp;Architecture context", `&nbsp;&nbsp;<sub><picture><img alt="Minor" src="x.svg" /></picture></sub> · Architecture context`, 1)
		if rows, ok := architectureRows(repeated + badged); !ok || len(rows) != 3 {
			t.Fatal("badged Architecture context row broke the listed rows", rows, ok)
		}
		if rows, ok := architectureRows(hostedActionableLayoutMarker + "\n" + badged); !ok || len(rows) != 0 {
			t.Fatal("Architecture context without listed rows was not read", rows, ok)
		}
		noted := strings.Replace(repeated, "Check comparison…", "Check comparison… <em>Also flagged inline.</em>", 1)
		if rows, ok := architectureRows(noted); noted == repeated || !ok || len(rows) != 3 {
			t.Fatal("a noted title hid its architecture finding", rows, ok)
		}
		for name, malformed := range map[string]string{
			"context outside inline section": repeated + contextRow + inline,
			"context with two rows":          repeated + strings.Replace(inline, architectureRowEnd, architectureRowEnd+"\n"+architectureRowStart+"\n"+architectureRowEnd, 1),
			"wrong severity":                 combine(left, strings.Replace(right, "severity:trivial", "severity:minor", 1)),
			"missing close":                  combine(left, strings.Replace(right, "</details>", "", 1)),
			"numeric-looking title":          combine(left, bucket("Trivial", "000", second)),
		} {
			if _, ok := architectureRows(malformed); ok || bodyOnlyReview(malformed) {
				t.Fatalf("%s accepted as a complete architecture inventory", name)
			}
		}
	})
	if _, ok := architectureRows(strings.Replace(body, " · 2</summary>", " · 3</summary>", 1)); ok {
		t.Fatal("ordinary declared count mismatch accepted")
	}
}

// FireController #237 (24 Dec 2026): one of three architecture titles showed a
// worker ID as inline code, and the reader gave up on the whole list.
func TestArchitectureTitleWithInlineCodeImports(t *testing.T) {
	var c realHostedCapture
	if err := json.Unmarshal([]byte(readArchitectureFixture(t, "coderabbit-hosted-architecture-code-title-237.json")), &c); err != nil {
		t.Fatal(err)
	}
	read := func(body string) HostedFindingInventory {
		t.Helper()
		snapshot := c.Snapshot
		snapshot.Reviews = slices.Clone(snapshot.Reviews)
		snapshot.Reviews[0].Body = body
		got, err := ExtractHostedFindingsWithBaseline(snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	body := c.Snapshot.Reviews[0].Body
	got := read(body)
	kinds := map[string]int{}
	for _, f := range got.Findings {
		kinds[f.Kind]++
	}
	if !got.Complete || len(got.CoverageLimits) != 0 || len(got.Findings) != 12 || kinds["architecture"] != 3 {
		t.Fatal(got.Complete, got.Reason, got.CoverageLimits, len(got.Findings), kinds)
	}
	i := slices.IndexFunc(got.Findings, func(f HostedFinding) bool {
		return strings.HasPrefix(f.Detail, "The new presence endpoint takes precedence")
	})
	if i < 0 || got.Findings[i].Severity != "info" {
		t.Fatal("the finding with code in its title", i)
	}
	// Other markup, or code left open, is still unreadable and holds the merge.
	title := "exact ID is <code>presence</code>.</summary>"
	for _, other := range []string{"exact ID is <code>presence.</summary>", "exact ID is <kbd>presence</kbd>.</summary>", "exact ID is <code><b>presence</b></code>.</summary>"} {
		edited := strings.Replace(body, title, other, 1)
		if edited == body || read(edited).Complete {
			t.Error("accepted", other)
		}
	}
}

// FireMUD #3585 (19 Dec 2026): a clean full review published only its
// standing summary, whose walkthrough quotes `protos/<service>/` in inline
// code. That literal text opens no element, so the run settles as clean.
func TestStandingSummaryInlineCodeTagSettles(t *testing.T) {
	trigger := time.Date(2026, 12, 19, 13, 3, 19, 0, time.UTC)
	finished := time.Date(2026, 12, 19, 13, 7, 49, 0, time.UTC)
	poster := Author{ID: 5009589, Login: "benhook1013", Kind: "User"}
	bot := Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_524b6089a1f3278ec3c11185af38a107", AttemptID: "review_attempt_32e0d22f25b37bb4017de038e9bf855e", HeadSHA: "3c9461e72217880431c1c29bff8acb5f49d060a2"}
	body, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	summary := readArchitectureFixture(t, "coderabbit-standing-codespan-3585.md")
	snapshot := HostedPublicationSnapshot{Complete: true, ObservedAt: finished.Add(standingSettle),
		IssueComments: []IssueComment{
			{ID: 7866421183, Body: summary, Author: bot, CreatedAt: time.Date(2026, 12, 19, 11, 45, 19, 0, time.UTC), UpdatedAt: finished},
			{ID: 7867509060, Body: body, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
		Reviews: []HostedReview{}, ReviewComments: []ReviewComment{}}
	got, err := ExtractHostedFindings(snapshot, intent, poster, bot, trigger)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || got.Publication.StandingZero == nil || got.Publication.StandingZero.ProviderRunID != "ba2a803e-918b-4624-bae5-f619b1576ca0" || len(got.Findings) != 0 {
		t.Fatal(err, got.Complete, got.Reason, got.Publication.State, got.Publication.Reason, len(got.Findings))
	}
	// A real unclosed tag outside inline code still fails closed.
	if _, ok := parseStandingZero(strings.Replace(summary, "`protos/<service>/` selects", "protos/<service>/ selects", 1)); ok {
		t.Fatal("unclosed tag accepted")
	}
}

func TestArchitectureRowKeepsItsCode(t *testing.T) {
	body := readArchitectureFixture(t, "coderabbit-review-architecture-170.md")
	for _, fence := range []string{"```", "~~~"} {
		code := fence + "go\n\tif x {\n" + architectureRowStart + "\n" + fence
		rows, ok := architectureRows(strings.Replace(body, architectureRowEnd, code+"\n"+architectureRowEnd, 1))
		if !ok || len(rows) != 1 || !strings.Contains(rows[0].Text, code) {
			t.Fatal(fence, ok, rows)
		}
	}
}

func TestStandingArchitectureRefusesAFindingAfterTheList(t *testing.T) {
	const list = "<!-- architecture_review_start -->\n**Architecture findings**\n- **Minor · security · observed:** One.\n\nClosing words.\n"
	const end = "<!-- architecture_review_end -->"
	if items, _, ok := standingArchitecture(list + "- an ordinary bullet\n" + end); !ok || len(items) != 1 {
		t.Fatal(ok, items)
	}
	if _, _, ok := standingArchitecture(list + "- **Major · security · observed:** Two.\n" + end); ok {
		t.Fatal("a later finding disappeared")
	}
}

func TestArchitectureContextOutsideInlineCommentsIsRefused(t *testing.T) {
	const block = "<details>\n<summary>&nbsp;&nbsp;Architecture context</summary>\n" + architectureRowStart + "\nx\n" + architectureRowEnd + "\n</details>\n"
	if _, sound := withoutInlineArchitectureContext("#### Inline Comments\n" + block + block); !sound {
		t.Fatal("context of inline items refused")
	}
	for _, heading := range []string{"# Other", "## Other", "### Other", "#### Other"} {
		if _, sound := withoutInlineArchitectureContext("#### Inline Comments\n" + block + "\n" + heading + "\n" + block); sound {
			t.Fatal("a later section's row disappeared", heading)
		}
	}
}

func TestSizeLimitOutranksAnEarlierReason(t *testing.T) {
	result := HostedFindingInventory{Complete: true}
	d := findingDecoder{inventory: &result}
	d.fail("finding_format_unsupported")
	d.fail("finding_title_limit")
	d.fail("finding_count_mismatch")
	if result.Reason != "finding_title_limit" {
		t.Fatal(result.Reason)
	}
}

func TestLongTitlesFitTheEvidenceLimit(t *testing.T) {
	wide := strings.Repeat("界", 300)
	for _, title := range []string{architectureHostedFinding(ArchitectureFinding{Severity: "Minor", Text: wide[:180*3]}, 1).Title, architectureHostedFinding(ArchitectureFinding{Severity: "Minor", Text: wide}, 1).Title, fallbackSentence(wide)} {
		if len(title) > maxHostedTitleBytes || !utf8.ValidString(title) || !strings.HasSuffix(title, "界…") {
			t.Errorf("%d bytes: %q", len(title), title)
		}
	}
}

func TestLegacyArchitectureRowsIgnoreHTMLExamples(t *testing.T) {
	const row = "### Architecture review (1)\n" + architectureRowStart + "\n<sub><picture>alt=\"Minor\"</picture></sub> Title\n" + architectureRowEnd
	for _, tag := range []string{"pre", "blockquote", "code", "textarea"} {
		example := "<" + tag + ">\n" + row + "\n</" + tag + ">"
		if rows, ok := legacyArchitectureRows(example); !ok || len(rows) != 0 {
			t.Errorf("%s counted a sample", tag)
		}
		real := strings.Replace(row, architectureRowEnd, example+"\n"+architectureRowEnd, 1)
		if rows, ok := legacyArchitectureRows(real); !ok || len(rows) != 1 || !strings.Contains(rows[0].Text, example) {
			t.Errorf("%s lost example in finding", tag)
		}
	}
}

func TestSummarySizeLimitOutranksEarlierBadInline(t *testing.T) {
	f := hfNew(t, nil, hfOutsideCategory(1, hfOutside(2, "a/source.go", "4", strings.Repeat("界", 200))))
	result := HostedFindingInventory{Reason: "finding_format_unsupported"}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	d.summary(f.snapshot.Reviews[0], true)
	if result.Complete || result.Reason != "finding_title_limit" {
		t.Fatal(result.Reason)
	}
}

func TestArchitectureCodeSpanAndClosingProse(t *testing.T) {
	t.Run("code span", func(t *testing.T) {
		body := readArchitectureFixture(t, "coderabbit-review-architecture-170.md")
		title := "Use `<code>` for inline samples."
		body = strings.Replace(body, "Project response compatibility is one-way.", title, 1)
		rows, ok := architectureRows(body)
		if !ok || len(rows) != 1 || !strings.HasPrefix(rows[0].Text, title) {
			t.Fatal("literal tag hid the end of the row")
		}
	})
	t.Run("after list", func(t *testing.T) {
		body := readArchitectureFixture(t, "coderabbit-standing-architecture-170.md")
		const end = "<!-- architecture_review_end -->"
		with := func(bullet string) string { return strings.Replace(body, end, "\nClosing words.\n"+bullet+"\n"+end, 1) }
		if _, ok := parseStandingZero(with("- **Major:** Another concern.")); ok {
			t.Fatal("lost unreadable architecture row")
		}
		if _, ok := parseStandingZero(with("- Read the guide.")); !ok {
			t.Fatal("ordinary closing bullet rejected")
		}
	})
}

func TestStandingArchitectureRecognisesOrdinaryListWithNarrative(t *testing.T) {
	body := "<!-- architecture_review_start -->\nSummary for readers.\n**Architecture findings**\n- **Minor \u00b7 maintainability \u00b7 observed:** One note.\n\nClosing narrative.\n<!-- architecture_review_end -->"
	items, present, ok := standingArchitecture(body)
	if !present || !ok || len(items) != 1 || items[0].Severity != "Minor" {
		t.Fatal("ordinary architecture list was not retained", present, ok, items)
	}
}

func TestStandingArchitectureRetainsContinuationParagraphs(t *testing.T) {
	body := "<!-- architecture_review_start -->\n**Architecture findings**\n" +
		"- **Minor · design · observed:** First paragraph.\n\n" +
		"  Continuation paragraph.\n  Another line.\n\n" +
		"- **Minor · design · observed:** Second item.\n\n" +
		"Closing narrative.\n<!-- architecture_review_end -->"
	items, present, ok := standingArchitecture(body)
	if !present || !ok || len(items) != 2 {
		t.Fatal("ordinary architecture list was not retained", present, ok, items)
	}
	if items[0].Text != "design · observed: First paragraph.\n\nContinuation paragraph.\nAnother line." ||
		items[1].Text != "design · observed: Second item." {
		t.Fatal("paragraph boundaries or item ownership changed", items)
	}
}

func TestStandingArchitectureRetainsExampleTextInActualFinding(t *testing.T) {
	body := "<!-- architecture_review_start -->\n**Architecture findings**\n" +
		"- **Minor · design · observed:** Preserve the documented example.\n" +
		"```markdown\n- **Minor · design · observed:** Example text.\n```\n" +
		"<!-- illustrative note\n- **Minor · design · observed:** Another example.\n-->\n" +
		"<!-- architecture_review_end -->"
	items, present, ok := standingArchitecture(body)
	if !present || !ok || len(items) != 1 {
		t.Fatal("ordinary examples split the actual finding", present, ok, items)
	}
	if !strings.Contains(items[0].Text, "Example text.") || !strings.Contains(items[0].Text, "Another example.") {
		t.Fatal("example text lost from the finding", items)
	}
}
