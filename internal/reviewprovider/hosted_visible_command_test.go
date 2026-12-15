package reviewprovider

import "testing"

func TestHostedReviewCommandBesideOrdinaryComment(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{"@coderabbitai review <!-- note -->", true},
		{"<!-- note --> @coderabbitai full review", true},
		{"<!-- note\nmore note --> @coderabbitai resume", true},
		{"<!-- note --> @coderabbitai review <!-- other note -->", true},
		{"<!-- @coderabbitai review -->", false},
		{"@coderabbitai <!-- note --> review", false},
		{"@coderabbitai rev<!-- note -->iew", false},
		{"@coderabbitai review<!-- note -->suffix", false},
		{"@coderabbitai review <!-- unfinished", false},
		{"<!-- malformed <!-- nested --> @coderabbitai review", false},
		{"<!-- malformed <!-- nested\n--> @coderabbitai review", false},
		{"> <!-- note --> @coderabbitai review", false},
		{"    <!-- note --> @coderabbitai review", false},
		{"~~~ <!-- note -->\n<!-- note --> @coderabbitai review\n~~~", false},
		{"<pre>\n<!-- note --> @coderabbitai review\n</pre>", false},
		{"<blockquote><!-- note --> @coderabbitai review</blockquote>", false},
	} {
		t.Run(c.body, func(t *testing.T) {
			if got := HasVisibleHostedReviewCommand(c.body); got != c.want {
				t.Fatalf("command visible = %t, want %t", got, c.want)
			}
		})
	}
}
