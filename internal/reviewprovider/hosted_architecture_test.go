package reviewprovider

import (
	"os"
	"strings"
	"testing"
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
