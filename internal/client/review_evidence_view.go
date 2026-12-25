package client

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

// ReviewEvidenceViewOptions selects an agent-sized view of retained evidence.
// The zero value returns the full evidence unchanged.
type ReviewEvidenceViewOptions struct {
	FindingFrom  int
	FindingLimit int // zero means every finding from FindingFrom
	Compact      bool
}

// Active reports whether the options select anything other than the full evidence.
func (o ReviewEvidenceViewOptions) Active() bool {
	return o.FindingFrom > 0 || o.FindingLimit > 0 || o.Compact
}

type ReviewEvidenceViewInfo struct {
	FindingFrom        int    `json:"finding_from"`
	FindingsReturned   int    `json:"findings_returned"`
	FindingsTotal      int    `json:"findings_total"`
	NextFindingFrom    *int   `json:"next_finding_from,omitempty"`
	Compact            bool   `json:"compact"`
	ReviewedFilesTotal int    `json:"reviewed_files_total"`
	Note               string `json:"note"`
}

// ReviewEvidenceView is retained evidence with a selected finding page. It is a
// read-side view only: stored evidence and finding indexes are unchanged.
type ReviewEvidenceView struct {
	ReviewEvidence
	View ReviewEvidenceViewInfo `json:"view"`
}

var (
	agentPromptBlock = regexp.MustCompile(`(?s)<!-- ai-agent-prompt:start -->.*?<!-- ai-agent-prompt:end -->`)
	htmlComment      = regexp.MustCompile(`(?s)<!--.*?-->`)
	pictureTag       = regexp.MustCompile(`(?s)<picture>.*?</picture>\s?`)
	extraBlankLines  = regexp.MustCompile(`\n{3,}`)
)

// htmlItemParts are the pieces of a finding CodeRabbit wrote as one HTML list
// item with a <div> per paragraph (FireController #236, 24 Dec 2026).
var htmlItemParts = regexp.MustCompile("(?s)```.*?```" +
	`|<pre><code(?: class="language-([\w-]+)")?>(.*?)</code></pre>` +
	`|<a href="([^"<>\s]+)">([^<>]*)</a>` +
	`|\s*</?(?:ol|ul|li)>\s*|<hr>|</?(?:div|details|summary|strong|em|code)>|&(?:#[0-9]+|#[xX][0-9A-Fa-f]+|[A-Za-z][A-Za-z0-9]*);`)

// unwrapHTMLItem writes only that exact shape as the Markdown CodeRabbit's
// other findings use. Escaped tags in the prose stay as the text they stand for.
func unwrapHTMLItem(detail string) string {
	if !strings.HasPrefix(detail, "<li><div>") {
		return detail
	}
	var out strings.Builder
	from := 0
	type htmlList struct {
		ordered bool
		items   int
	}
	var lists []htmlList // the open lists, outermost first
	innerEnd := -1       // where the last list inside another one ended
	marker := func(list htmlList) string {
		if list.ordered {
			return fmt.Sprintf("%d. ", list.items)
		}
		return "- "
	}
	for _, m := range htmlItemParts.FindAllStringSubmatchIndex(detail, -1) {
		out.WriteString(detail[from:m[0]])
		from = m[1]
		switch part := detail[m[0]:m[1]]; {
		case strings.HasPrefix(part, "```"):
			out.WriteString(part)
		case m[4] >= 0:
			language, body := "", strings.TrimSuffix(html.UnescapeString(detail[m[4]:m[5]]), "\n")
			if m[2] >= 0 {
				language = detail[m[2]:m[3]]
			}
			fence := "```"
			for strings.Contains(body, fence) {
				fence += "`"
			}
			out.WriteString("\n\n" + fence + language + "\n" + body + "\n" + fence + "\n\n")
		case m[6] >= 0:
			out.WriteString("[" + html.UnescapeString(detail[m[8]:m[9]]) + "](" + html.UnescapeString(detail[m[6]:m[7]]) + ")")
		case part[0] == '&':
			out.WriteString(html.UnescapeString(part))
		default:
			part = strings.TrimSpace(part)
			switch tag := strings.Trim(part, "</>"); tag {
			case "ol", "ul":
				switch {
				case part[1] != '/':
					if lists = append(lists, htmlList{ordered: tag == "ol"}); len(lists) > 1 {
						out.WriteString("\n")
						continue
					}
				case len(lists) > 1:
					lists, innerEnd = lists[:len(lists)-1], m[1]
					continue
				default:
					lists = nil
				}
				out.WriteString("\n\n")
			case "li":
				switch {
				case len(lists) == 0:
					out.WriteString("\n\n")
				case part[1] == '/':
					if m[0] != innerEnd {
						out.WriteString("\n")
					}
				default:
					for _, outer := range lists[:len(lists)-1] {
						out.WriteString(strings.Repeat(" ", len(marker(outer))))
					}
					lists[len(lists)-1].items++
					out.WriteString(marker(lists[len(lists)-1]))
				}
			case "strong":
				out.WriteString("**")
			case "em":
				out.WriteString("_")
			case "code":
				out.WriteString("`")
			default:
				out.WriteString("\n\n")
			}
		}
	}
	out.WriteString(detail[from:])
	return out.String()
}

// CompactFindingDetail drops only provider presentation that repeats or
// decorates the finding: CodeRabbit's agent-prompt block (a restatement of the
// same finding), HTML comments, icon markup and the HTML around a list-item
// finding. The finding prose is kept.
func CompactFindingDetail(detail string) string {
	out := agentPromptBlock.ReplaceAllString(detail, "")
	out = htmlComment.ReplaceAllString(out, "")
	out = pictureTag.ReplaceAllString(out, "")
	out = unwrapHTMLItem(strings.TrimSpace(out))
	out = extraBlankLines.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// ViewReviewEvidence returns a page of findings and, when compact, finding
// detail without provider decoration and without the reviewed file list.
func ViewReviewEvidence(e ReviewEvidence, o ReviewEvidenceViewOptions) ReviewEvidenceView {
	all := e.Capture.Findings
	from := o.FindingFrom
	if from > len(all) {
		from = len(all)
	}
	end := len(all)
	if o.FindingLimit > 0 && from+o.FindingLimit < end {
		end = from + o.FindingLimit
	}
	page := make([]ReviewEvidenceFinding, 0, end-from)
	for _, finding := range all[from:end] {
		if o.Compact {
			finding.Detail = CompactFindingDetail(finding.Detail)
		}
		page = append(page, finding)
	}
	info := ReviewEvidenceViewInfo{FindingFrom: from, FindingsReturned: len(page), FindingsTotal: len(all), Compact: o.Compact, ReviewedFilesTotal: len(e.Capture.ReviewedFiles)}
	if end < len(all) {
		next := end
		info.NextFindingFrom = &next
	}
	info.Note = "Finding indexes are the stored zero-based indexes used by decide/fix calls."
	if o.Compact {
		info.Note += " Compact view: CodeRabbit agent-prompt blocks, HTML comments, icons and wrapper HTML are left out of detail and reviewed_files is empty; read without compact for the full stored text."
	}
	e.Capture.Findings = page
	if o.Compact {
		e.Capture.ReviewedFiles = []string{}
	}
	return ReviewEvidenceView{ReviewEvidence: e, View: info}
}
