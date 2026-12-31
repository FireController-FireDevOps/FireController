package client

import (
	"strings"
	"testing"
)

func TestCompactFindingDetailEscapedBacktickRun(t *testing.T) {
	for _, input := range []string{
		"Use " + "\\\x60\x60<!-- literal -->\x60 here.",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("ambiguous run changed: %q, want %q", got, input)
		}
	}
	for _, want := range []string{
		"Use " + "\\\x60\x60<!-- literal -->\x60 here.",
		"Use " + "\\\x60\x60\x60<!-- literal -->\x60\x60 here.",
		"Use `<!-- literal -->\\` here.",
		"Use ``<!-- literal -->\\`` here.",
		"Use \\\\``<!-- literal -->`` here.",
	} {
		if got := CompactFindingDetail(want + " <!-- metadata -->"); got != want {
			t.Errorf("supported run changed: %q, want %q", got, want)
		}
	}
}

func TestCompactFindingDetailNoteDescribesFallback(t *testing.T) {
	var e ReviewEvidence
	detail := "Finding\r<!-- decoration -->"
	e.Capture.Findings = []ReviewEvidenceFinding{{Detail: detail}}
	e.Capture.ReviewedFiles = []string{"example.go"}
	view := ViewReviewEvidence(e, ReviewEvidenceViewOptions{Compact: true})
	if view.Capture.Findings[0].Detail != detail || len(view.Capture.ReviewedFiles) != 0 ||
		!strings.Contains(view.View.Note, "best effort") || !strings.Contains(view.View.Note, "original detail") ||
		!strings.Contains(view.View.Note, "reviewed_files is empty") {
		t.Fatalf("compact fallback view: %+v", view)
	}
}
