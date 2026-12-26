package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

const richTestSummary = "<summary><strong>Pre-merge checks: <sup><picture><img src=\"https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-counter-failed-14-v2.svg\" width=\"14\" height=\"14\" align=\"middle\" alt=\"Failed\" title=\"Failed\"></picture></sup> 1</strong></summary>"
const richTestRow = "| <code>Description check</code> | " + richPreMergeWarning + " | The description omits a section. | Add the section. |"

func TestHostedPreMergeRichExactPublication(t *testing.T) {
	for _, mode := range []string{"legitimate", "wrong row count", "repeated row", "duplicate envelope", "mixed legacy", "mixed architecture",
		"unsupported row", "prompt only", "nested envelope", "wrong author", "wrong comparison", "missing run", "duplicate run", "missing allowance", "missing trigger", "inline root", "missing files"} {
		t.Run(mode, func(t *testing.T) {
			s, intent, poster, bot, earliest := publicationFixture(t)
			root := s.ReviewComments[0]
			s.ReviewComments = []ReviewComment{}
			parent := strings.Repeat("a", 40)
			tick := string(rune(96))
			envelope := "<details>\n" + richTestSummary + "\n<dl>\n<dd>\n<br>\n\n" +
				"| Check name | Status | Explanation | Resolution |\n| :---- | :----: | :---- | :---- |\n" + richTestRow + "\n\n</dd>\n</dl>\n</details>\n"
			extras := "\n<details>\n<summary>Prompt to fix all issues</summary>\n\n" +
				tick + tick + tick + "\nFailed pre-merge checks:\n- Description check:\n" + richTestSummary + "\n" + tick + tick + tick + "\n\n</details>\n"
			run := "- **Run ID**: " + tick + publicationTestID + tick + "\n"
			files := "<details>\n<summary>📒 Files selected for processing: 1</summary>\n\n* " + tick + "tools/example.go" + tick + "\n\n</details>\n"
			allowance := "**Included review availability:** This review used your included allowance. Your plan provides up to 1 included review per hour; 0 remain after this review.\n"
			switch mode {
			case "wrong row count":
				envelope = strings.Replace(envelope, " 1</strong>", " 2</strong>", 1)
			case "repeated row":
				envelope = strings.Replace(envelope, " 1</strong>", " 2</strong>", 1)
				envelope = strings.Replace(envelope, richTestRow, richTestRow+"\n"+richTestRow, 1)
			case "duplicate envelope":
				extras += envelope
			case "mixed legacy":
				extras += "\n**Failed pre-merge checks (1)**\n\n- Description check\n"
			case "mixed architecture":
				extras += "\n#### Architecture Findings\n\n<details>\n<summary>Architecture concern</summary>\n\nAdditional evidence.\n</details>\n"
			case "unsupported row":
				envelope = strings.Replace(envelope, "![Warning]", "![Not rated]", 1)
			case "prompt only":
				extras = "<details>\n<summary>Prompt to fix all issues</summary>\n\n" + tick + tick + tick + "\n" + envelope + tick + tick + tick + "\n\n</details>\n"
				envelope = ""
			case "nested envelope":
				envelope = "<details>\n<summary>Example</summary>\n\n" + envelope + "\n</details>\n"
			case "wrong author":
				s.Reviews[0].Author = poster
			case "missing run":
				run = ""
			case "duplicate run":
				run += run
			case "missing allowance":
				allowance = ""
			case "missing trigger":
				s.IssueComments = nil
			case "inline root":
				s.ReviewComments = []ReviewComment{root}
			case "missing files":
				files = ""
			}
			s.Reviews[0].Body = "<!-- coderabbit-ai-generated:v1 -->\n\n" + envelope + extras +
				run + hostedScopeDeclaration(parent, intent.HeadSHA) + "\n" + files + allowance +
				"<!-- This is an auto-generated comment by CodeRabbit for review status -->\n\n" + publicationTestMarker(1, 1)
			for _, extract := range []func(HostedPublicationSnapshot, HostedTriggerIntent, Author, Author, time.Time) (HostedFindingInventory, error){
				ExtractHostedFindings, ExtractHostedFindingsLenient,
			} {
				got, err := extract(s, intent, poster, bot, earliest)
				if err != nil {
					t.Fatal(err)
				}
				anchor := parent
				if mode == "wrong comparison" {
					anchor = strings.Repeat("b", 40)
				}
				_, exact := ResolveHostedComparison(got.Publication, intent.HeadSHA, anchor, anchor)
				if mode == "legitimate" {
					if !got.Complete || !exact || len(got.Findings) != 0 || len(got.CoverageLimits) != 1 ||
						got.CoverageLimits[0] != "CodeRabbit reported a pre-merge check warning: Description check." {
						t.Fatalf("expected one note and no findings, exact=%v state=%s reason=%s notes=%q", exact, got.Publication.State, got.Reason, got.CoverageLimits)
					}
				} else if mode == "wrong comparison" {
					if exact {
						t.Fatal("foreign comparison was admitted")
					}
				} else if got.Publication.preMergeReviewed {
					t.Fatalf("unproved rich check found eligible: %s %q", got.Reason, got.CoverageLimits)
				}
			}
		})
	}
}
