package reviewprovider

import "testing"

func TestPublicationLinkOwnerEscapedTitleDelimiters(t *testing.T) {
	for _, title := range []string{
		`"Say \"hello\" then read"`,
		`'It\'s a guide'`,
		`(Read \(the guide\))`,
		`"Read the guide"`,
	} {
		for _, link := range []string{"[guide](/guide " + title + ")", "[guide]: /guide " + title} {
			if got := publicationLinkOwner.FindString(link); got != link {
				t.Errorf("link title not fully recognized: %q, got %q", link, got)
			}
		}
	}
}

func TestFindingTextareaCountsOnlyTextAfterCompleteOpeningTag(t *testing.T) {
	for _, tc := range []struct {
		body   string
		hidden int
	}{
		{"<textarea title=\"steps > notes\">\nplain example\n</textarea>\nordinary text", 3},
		{"<textarea\n title=\"steps > notes\">\nplain example\n</textarea>\nordinary text", 4},
		{"<textarea>plain example</textarea>\nordinary text", 1},
	} {
		lines, closed := findingLines(tc.body)
		if !closed || len(lines) != tc.hidden+1 {
			t.Fatalf("unexpected textarea scan: %v, %t", lines, closed)
		}
		for i, line := range lines {
			if line.hidden != (i < tc.hidden) {
				t.Errorf("line %d visibility mismatch for %q", i, tc.body)
			}
		}
	}
}
