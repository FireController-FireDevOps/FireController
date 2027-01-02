package reviewprovider

import (
	"regexp"
	"strconv"
	"strings"
)

// CodeRabbit changes its review layout often. The strict envelope parsers
// accept the layouts seen so far; this one reads the same facts from any
// layout instead: the generated marker, one Run ID, the reviewed head, the
// counted list of selected files and, when present, the actionable count.
// It never reads text inside prompt or example blocks, and every fact must be
// unambiguous: one Run ID, every head claim (comparison line, configured
// commit or file) naming the reviewed head, and no file both selected and
// ignored. Wording and block order are not facts and are ignored.

var looseSelectedHeader = regexp.MustCompile(`Files selected for processing: (0|[1-9][0-9]{0,4})$`)
var looseActionable = regexp.MustCompile(`^Actionable comments\b.*[0-9]`)
var looseTag = regexp.MustCompile(`<[^<>]*>`)
var looseFileListEntry = regexp.MustCompile(`^(?:(?:[-*+]|[0-9]+[.)])\s+|<li(?:\s|>))`)

// parseSubmittedReviewLoose returns count -1 when the review states no
// actionable count; the attached inline roots are then the inventory.
func parseSubmittedReviewLoose(body, head string) (run string, count int, selected map[string]bool, ok bool) {
	count = -1
	if !validBody(body) {
		return
	}
	lines, sound := findingLines(body)
	if !sound {
		return
	}
	lines = metadataQuotedLines(lines)
	first := -1
	for i, line := range lines {
		if line.text != "" {
			first = i
			break
		}
	}
	if first < 0 || lines[first].text != "<!-- coderabbit-ai-generated:v1 -->" {
		return
	}
	headSeen, counts, ignored := false, 0, map[string]bool{}
	// A paragraph can contain a soft-wrapped declaration. Only a supported
	// single-line heading may supply the count. Check the remaining visible
	// text with the same declaration grammar as additional-only reviews.
	var paragraph strings.Builder
	invalidCount := func() bool {
		defer paragraph.Reset()
		return paragraph.Len() > 0 && hasSubmittedActionableClaim(strings.ReplaceAll(paragraph.String(), "&amp;nbsp;", "&nbsp;"))
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.hidden && !line.code && strings.Contains(line.text, "cr-comment") {
			// A finding marker inside an HTML comment cannot be placed.
			return "", -1, nil, false
		}
		if line.hidden || line.quote != 0 {
			if line.hidden && !line.code && line.quote == 0 {
				// Visible text on a mixed comment line may refuse a result,
				// never supply a new proof of count or comparison.
				visible := strings.TrimSpace(line.countText)
				if hasSubmittedActionableClaim(visible) || hasBareSubmittedActionableLabel(visible) ||
					strings.HasPrefix(visible, "- **Commit**: ") || strings.HasPrefix(visible, "- **File**: ") ||
					hostedComparisonLine.MatchString(visible) {
					return "", -1, nil, false
				}
			}
			continue
		}
		if line.text == "<details>" {
			end, valid := findingBlock(lines, i, 0)
			if !valid {
				return
			}
			if looseExample(lines, i, end) {
				i = end
				continue
			}
		}
		if match := standingRunID.FindStringSubmatch(line.text); match != nil {
			if run != "" && run != match[1] {
				return "", -1, nil, false
			}
			run = match[1]
		}
		for prefix, kind := range map[string]string{"- **Commit**: ": "commit", "- **File**: ": "blob"} {
			// Unsupported rendered configuration labels can contradict
			// the reviewed head, but never supply new comparison proof.
			rendered := strings.TrimSpace(submittedRenderedCountText(line.text))
			if strings.HasPrefix(rendered, strings.TrimSpace(prefix)) && !strings.HasPrefix(line.text, prefix) {
				return "", -1, nil, false
			}
			if value, found := strings.CutPrefix(line.text, prefix); found {
				if configured, proven := standingConfigurationHead(value, kind); !proven || configured != head {
					return "", -1, nil, false
				}
			}
		}
		if match := standingIgnoredFile.FindStringSubmatch(line.text); match != nil {
			ignored[match[1]] = true
		}
		if match := hostedComparisonLine.FindStringSubmatch(line.text); match != nil {
			if strings.Trim(match[2], "`") != head {
				return "", -1, nil, false
			}
			headSeen = true
		}
		if read, valid := publicationActionableCount(line.text); valid && strings.Contains(line.text, "Actionable comments posted") {
			if invalidCount() {
				return "", -1, nil, false
			}
			count = read
			counts++
		} else if line.text == "" {
			if invalidCount() {
				return "", -1, nil, false
			}
		} else {
			if submittedOrderedListStart.MatchString(line.text) && invalidCount() {
				return "", -1, nil, false
			}
			if hasBareSubmittedActionableLabel(line.text) || looseActionable.MatchString(looseRendered(line.text)) {
				return "", -1, nil, false
			}
			paragraph.WriteString(line.text)
			paragraph.WriteByte('\n')
		}
		if match := looseSelectedHeader.FindStringSubmatch(strings.TrimSpace(looseTag.ReplaceAllString(line.text, ""))); match != nil && strings.HasPrefix(line.text, "<summary>") {
			if selected != nil {
				return "", -1, nil, false
			}
			total, _ := strconv.Atoi(match[1])
			if selected = looseSelectedFiles(lines, i); total == 0 || len(selected) != total {
				return "", -1, nil, false
			}
		}
	}
	// The review-status footer proves the body was not cut short; only a
	// publication marker may follow it.
	footer := false
	for _, line := range lines {
		switch {
		case line.text == "":
		case line.text == "<!-- This is an auto-generated comment by CodeRabbit for review status -->" && line.quote == 0:
			footer = true
		case footer && publicationMarker.MatchString(line.text):
		default:
			footer = false
		}
	}
	if invalidCount() || !footer || run == "" || !headSeen || selected == nil || counts > 1 || count > 200 {
		return "", -1, nil, false
	}
	for path := range ignored {
		if selected[path] {
			return "", -1, nil, false
		}
	}
	return run, count, selected, true
}

// looseSelectedFiles reads the files listed under the summary at line i; nil
// when the list cannot be read in full.
func looseSelectedFiles(lines []findingLine, i int) map[string]bool {
	if i == 0 || lines[i-1].text != "<details>" {
		return nil
	}
	end, valid := findingBlock(lines, i-1, 0)
	if !valid {
		return nil
	}
	selected := map[string]bool{}
	for j := i + 1; j < end; j++ {
		if lines[j].hidden || lines[j].quote != 0 {
			continue
		}
		if lines[j].text == "<details>" {
			if nested, valid := findingBlock(lines, j, 0); valid && looseExample(lines, j, nested) {
				j = nested
				continue
			}
		}
		if path := standingFile.FindStringSubmatch(lines[j].text); path != nil {
			if !validRepoPath(path[1]) || selected[path[1]] {
				return nil
			}
			selected[path[1]] = true
		} else if looseFileListEntry.MatchString(strings.TrimSpace(lines[j].text)) {
			// An unrecognized list row cannot establish complete file coverage.
			return nil
		}
	}
	return selected
}

// looseExample reports a collapsed prompt or example, whose text states nothing
// about the review.
func looseExample(lines []findingLine, start, end int) bool {
	label := hostedComparisonLabel(nextFindingText(lines, start+1, end))
	return strings.HasPrefix(label, "prompt") || label == "example"
}

// looseRendered is a line's text without heading marks, emphasis and tags.
func looseRendered(text string) string {
	text = looseTag.ReplaceAllString(publicationHeadingMark.ReplaceAllString(text, ""), "")
	return strings.Join(strings.Fields(strings.NewReplacer("*", "", "_", "").Replace(text)), " ")
}

func metadataQuotedLines(lines []findingLine) []findingLine {
	// HTML quotes can contain examples of the run ID or selected files.
	// Mark them only in this metadata reader, since real finding bodies
	// elsewhere in the same review can also be wrapped in blockquotes.
	depth := 0
	for i, l := range lines {
		if l.hidden || l.quote != 0 {
			continue
		}
		quoted := depth > 0
		for _, tag := range findingQuotedHTML.FindAllString(findingPreStructuralText(l.text), -1) {
			if strings.HasPrefix(tag, "</") {
				depth = max(0, depth-1)
			} else {
				depth++
			}
		}
		if quoted && depth > 0 {
			lines[i].quote = 1
		}
	}
	return lines
}
