package reviewprovider

import (
	"regexp"
	"strconv"
	"strings"
)

// The provider emits this summary for a compact pre-merge warning table.
// The icon URLs are inert identifying literals; no external resource is read.
var richPreMergeHeader = regexp.MustCompile("^<summary><strong>Pre-merge checks: <sup><picture><img src=\"https://storage[.]googleapis[.]com/coderabbit_public_assets/pre-merge-checks-counter-failed-14-v2[.]svg\" width=\"14\" height=\"14\" align=\"middle\" alt=\"Failed\" title=\"Failed\"></picture></sup> ([1-9][0-9]?)</strong></summary>$")
var richPreMergeName = regexp.MustCompile("^<code>([A-Za-z0-9][A-Za-z0-9 ._/()-]{0,119})</code>$")
var richPreMergeSeparator = regexp.MustCompile("^:?-{3,}:?$")

const richPreMergeWarning = "![Warning](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-warning.svg)"

// Recognize exactly the initial, non-nested check envelope and its complete
// table. Explanation and resolution are never consumed as instructions or used
// to supply findings; only the bounded check name is projected as a note.
func richPreMergeCheckNames(body string) []string {
	if !validBody(body) {
		return nil
	}
	lines, sound := findingLines(body)
	if !sound || len(lines) == 0 || lines[0].text != "<!-- coderabbit-ai-generated:v1 -->" {
		return nil
	}
	i := 1
	for i < len(lines) && lines[i].text == "" {
		i++
	}
	if i+1 >= len(lines) || lines[i].text != "<details>" || lines[i].hidden || lines[i].quote != 0 {
		return nil
	}
	end, ok := findingBlock(lines, i, 0)
	if !ok || lines[i+1].hidden || lines[i+1].quote != 0 {
		return nil
	}
	m := richPreMergeHeader.FindStringSubmatch(lines[i+1].text)
	if m == nil {
		return nil
	}
	want, _ := strconv.Atoi(m[1])
	if want > 10 {
		return nil
	}
	var block []string
	for _, line := range lines[i+2 : end] {
		if line.hidden || line.code || line.quote != 0 {
			return nil
		}
		if line.text != "" {
			block = append(block, line.text)
		}
	}
	if len(block) != want+7 || strings.Join(block[:3], "") != "<dl><dd><br>" || strings.Join(block[len(block)-2:], "") != "</dd></dl>" {
		return nil
	}
	head := richPreMergeCells(block[3])
	if len(head) != 4 || strings.Join(head, "|") != "Check name|Status|Explanation|Resolution" {
		return nil
	}
	div := richPreMergeCells(block[4])
	if len(div) != 4 {
		return nil
	}
	for _, cell := range div {
		if !richPreMergeSeparator.MatchString(cell) {
			return nil
		}
	}
	seen := map[string]bool{}
	names := make([]string, 0, want)
	for _, row := range block[5 : len(block)-2] {
		cells := richPreMergeCells(row)
		if len(cells) != 4 || cells[1] != richPreMergeWarning || cells[2] == "" || cells[3] == "" {
			return nil
		}
		name := richPreMergeName.FindStringSubmatch(cells[0])
		if name == nil || seen[strings.ToLower(name[1])] {
			return nil
		}
		seen[strings.ToLower(name[1])] = true
		names = append(names, name[1])
	}
	return names
}

func richPreMergeCells(text string) []string {
	inner, ok := strings.CutPrefix(text, "|")
	if !ok || !strings.HasSuffix(inner, "|") {
		return nil
	}
	cells := strings.Split(strings.TrimSuffix(inner, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}
