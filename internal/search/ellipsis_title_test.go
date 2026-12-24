package search

import (
	"strings"
	"testing"
)

func TestLiteralEllipsisIsPartOfLeadingTitle(t *testing.T) {
	for _, fixture := range []struct{ body, title, want string }{
		{"Deploy now", "Deploy…", "Deploy now"},
		{"Deploy… now", "Deploy…", "now"},
		{"Deploy…", "Deploy…", ""},
		{"Deploy…ment now", "Deploy…", "Deploy…ment now"},
	} {
		if got := plainText(fixture.body, fixture.title); got != fixture.want {
			t.Errorf("plainText(%q, %q) = %q; want %q", fixture.body, fixture.title, got, fixture.want)
		}
	}
}

func TestPlainTextPreservesCodeAndDropsHiddenComments(t *testing.T) {
	for _, fixture := range []struct{ body, title, want string }{
		{"Before <!-- secret\nmore secret --> after", "", "Before  after"},
		{"Before <!-- hidden `secret`\n**private** --> after", "", "Before  after"},
		{"Use `Promise<string>`, `docs/**`, or `Map[int](x)`.", "", "Use Promise<string>, docs/**, or Map[int](x)."},
		{"``literal `code` and <!-- visible -->`` **bold**", "", "literal `code` and <!-- visible --> bold"},
		{"<span>visible</span> [label](https://example.test) **bold**", "", "visible label bold"},
		{"[`Map<int>`](https://example.test)", "", "Map<int>"},
		{"Unmatched ` before <!-- hidden\ntext --> next", "", "Unmatched ` before  next"},
		{"Escaped \\` before <!-- hidden --> next `", "", "Escaped \\` before  next `"},
		{"`Promise<string>` then details", "`Promise<string>`", "then details"},
		{"Unmatched ` before paragraph\n\n<!-- hidden --> after `", "", "Unmatched ` before paragraph\n\n after `"},
		{"`  multiple\nlines  `", "", "multiple lines"},
		{"[label <!-- hidden](dest) private --> after", "", "[label  after"},
		{"[prefix `literal](target) <tag>` tail", "", "[prefix literal](target) <tag> tail"},
		{"[prefix ``literal](target) ` <tag>`` tail", "", "[prefix literal](target) ` <tag> tail"},
		{"[escaped \\`literal](dest) next `", "", "escaped \\`literal next `"},
		{"[before `<!-- visible -->`](dest) after", "", "before <!-- visible --> after"},
		{"[before <!-- hidden `x --> text](dest) next `", "", "before  text next `"},
	} {
		if got := plainText(fixture.body, fixture.title); got != fixture.want {
			t.Errorf("plainText(%q, %q) = %q; want %q", fixture.body, fixture.title, got, fixture.want)
		}
	}
}

func TestSearchPreservesLiteralEllipsisAndGeneratedShortenedNoteTitle(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "Deploy…", "Deploy now")
	note := f.note("one", "# Deploy…\nDeploy now")
	observation := review(0, "run-ellipsis", "Deploy now")
	observation.Queue[0].Runs[0].Findings[0].Title = "Deploy…"
	f.write("POST", "project_one/reviews/observations", observation)
	// A genuinely shortened first line retains the full body for indexing.
	longTitle := strings.Repeat("word ", 32) + "tailproof"
	longNote := f.note("one", longTitle+"\nBody remains.")
	f.must(f.index.follow(t.Context()))

	results := f.search("one", "deploy", "")
	if len(results.Items) != 3 {
		t.Fatalf("wanted each literal-titled kind: %+v", results)
	}
	for _, item := range results.Items {
		if item.Title != "Deploy…" || item.Snippet != "Deploy now" {
			t.Errorf("lost literal title distinction for %s: %+v", item.Kind, item)
		}
		if item.Kind == "job" && item.ID != job || item.Kind == "note" && item.ID != note {
			t.Errorf("unexpected search item: %+v", item)
		}
	}

	result := f.search("one", "tailproof", "&kind=note")
	if len(result.Items) != 1 || result.Items[0].ID != longNote ||
		result.Items[0].Title != strings.TrimSpace(strings.Repeat("word ", 32))+"…" ||
		result.Items[0].Snippet != "tailproof Body remains." {
		t.Fatalf("generated shortened title must still remove its duplicate prefix: %+v", result)
	}
}

func TestNoteTitleTruncationDoesNotCreateExactWord(t *testing.T) {
	f := newFixture(t)
	prefix := strings.Repeat("a", 160)
	note := f.note("one", prefix+"a\nBody remains.")
	f.must(f.index.follow(t.Context()))
	if result := f.search("one", `"`+prefix+`"`, "&kind=note"); len(result.Items) != 0 {
		t.Fatalf("display truncation created an indexed exact word: %+v", result)
	}
	result := f.search("one", prefix, "&kind=note")
	if len(result.Items) != 1 || result.Items[0].ID != note || result.Items[0].Title != prefix+"…" {
		t.Fatalf("prefix search/display title changed: %+v", result)
	}
}
