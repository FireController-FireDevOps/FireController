package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectedCommandCatalogueMatchesParentParser(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-read-by-parser.json")
	hash := strings.Repeat("a", 64)
	cases := []struct {
		operation string
		args      []string
	}{
		{"search all", []string{"search", "all", "backup"}},
		{"search jobs", []string{"search", "jobs", "backup", "--limit", "1"}},
		{"search notes", []string{"search", "notes", "backup"}},
		{"search findings", []string{"search", "findings", "backup"}},
		{"jobs changes", []string{"jobs", "changes", "--days", "7"}},
		{"import state", []string{"import", "state"}},
		{"import preview", []string{"import", "preview", "--file", file}},
		{"import apply", []string{"import", "apply", "--file", file, "--preview", hash, "--key", "selected-key"}},
		{"map import-preview", []string{"map", "import-preview", "--file", file}},
		{"map import-apply", []string{"map", "import-apply", "--file", file, "--preview-sha256", hash, "--key", "selected-key"}},
		{"map import-read", []string{"map", "import-read", "source"}},
		{"map import-history", []string{"map", "import-history", "source", "--limit", "1"}},
		{"map import-revision", []string{"map", "import-revision", "source", "1"}},
	}
	paths := cliCommandPaths(t)
	for _, test := range cases {
		if _, ok := parseInvocation(test.args); !ok {
			t.Fatalf("advertised command rejected: %s", test.operation)
		}
		if !paths[test.operation] {
			t.Fatalf("documentation registry missing %s", test.operation)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, group := range []string{"jobs", "notes", "inbox", "map", "import", "search"} {
		var out, diagnostic bytes.Buffer
		if code := RunContext(ctx, []string{"--profiles-file", file, group, "help"}, nil, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 || out.Len() > 4096 {
			t.Fatalf("local group help unavailable: %s code=%d", group, code)
		}
		for _, op := range selectedHelpGroups[group] {
			usage := group + " " + op + " --help"
			if !strings.Contains(out.String(), usage) {
				t.Fatalf("group help omits %s", usage)
			}
			out, diagnostic = bytes.Buffer{}, bytes.Buffer{}
			if code := RunContext(ctx, []string{"help", group, op}, nil, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 || strings.Contains(out.String(), file) {
				t.Fatalf("local operation help unavailable: %s", usage)
			}
			out, diagnostic = bytes.Buffer{}, bytes.Buffer{}
			RunContext(ctx, []string{group, "help"}, nil, &out, &diagnostic)
		}
	}
}

func TestSearchHelpPreservesLiteralPhraseQuotes(t *testing.T) {
	for _, op := range []string{"all", "jobs", "notes", "findings"} {
		var out, diagnostic bytes.Buffer
		if code := RunContext(t.Context(), []string{"search", op, "--help"}, nil, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 {
			t.Fatalf("local search help unavailable: %s", diagnostic.String())
		}
		var help operationHelpResponse
		if err := json.Unmarshal(out.Bytes(), &help); err != nil {
			t.Fatal(err)
		}
		if help.Example != "fc search "+op+` '"restore backup"'` ||
			!strings.Contains(strings.Join(help.Semantics, " "), "literal double quotes") {
			t.Fatalf("phrase help lost shell quoting: %+v", help)
		}
		// POSIX outer single quotes group the argument but preserve its inner
		// double quotes. Shell grouping quotes on their own disappear.
		phrase, ok := parseSearch(op, []string{`"restore backup"`})
		words, wordsOK := parseSearch(op, []string{"restore backup"})
		if !ok || !wordsOK || phrase.Query != `"restore backup"` || words.Query != "restore backup" {
			t.Fatal("search parser lost the distinct phrase syntax", phrase, words)
		}
	}
}

func TestSearchEndOfOptionsPreservesLiteralQueryAndBinding(t *testing.T) {
	cases := []struct {
		args                                 []string
		query, profile, profilesFile, cursor string
		limit                                int
	}{
		{[]string{"search", "notes", "--", "--force"}, "--force", "", "", "", 0},
		{[]string{"--profile", "bound", "search", "notes", "--limit", "7", "--profiles-file=profiles.json", "--", "--profile", "--limit=2", "--force"}, "--profile --limit=2 --force", "bound", "profiles.json", "", 7},
		{[]string{"search", "jobs", "one", "--cursor", "cursor", "--", "--help", "--profiles-file", "literal"}, "one --help --profiles-file literal", "", "", "cursor", 0},
		{[]string{"search", "notes", "--", `"--force"`}, `"--force"`, "", "", "", 0},
		{[]string{"search", "notes", "word", "--cursor", "--", "--profile", "bound"}, "word", "bound", "", "--", 0},
	}
	for _, tc := range cases {
		call, ok := parseInvocation(tc.args)
		if !ok || call.search == nil || call.search.Query != tc.query || call.profile != tc.profile || call.profilesFile != tc.profilesFile ||
			call.search.Cursor != tc.cursor || call.search.Limit != tc.limit || call.operationHelp != "" {
			t.Fatalf("args %v: got %+v, search %+v", tc.args, call, call.search)
		}
	}
	for _, args := range [][]string{
		{"search", "notes", "--force"},
		{"search", "notes", "--"},
		{"search", "notes", "--limit", "bad", "--", "--force"},
	} {
		if _, ok := parseInvocation(args); ok {
			t.Fatalf("accepted invalid pre-marker arguments %v", args)
		}
	}
}
