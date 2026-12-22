package cli

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Skills and docs ship with the tree they describe, so every `fc` command and
// MCP tool they name must exist in this tree. A stack slice that ships
// guidance ahead of the feature it describes fails here.
//
// This file depends on nothing else in the package's tests, so it can travel
// unchanged into any slice. The CLI registry reads command paths from parser
// route declarations. The MCP registry is the docs/mcp.md tool table,
// which mcpadapter's inventory test pins to SDK discovery.

const docRepoRoot = "../.."

var (
	docInlineCode = regexp.MustCompile("`([^`\n]+)`")
	docWord       = regexp.MustCompile(`^[a-z][a-z-]*$`)
	docToolName   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)
	docToolCall   = regexp.MustCompile(`^([a-z][a-z0-9]*(?:_[a-z0-9]+)+)\([^()\n]*\)$`)
	mcpTableRow   = regexp.MustCompile("^\\| `([a-z][a-z0-9_]*)` \\|")
)

// Identifiers shaped like tool names that are storage tables, not tools.
var docToolNameExceptions = map[string]bool{
	"inbox_messages":             true,
	"tracking_item_history":      true,
	"tracking_milestone_history": true,
	"worker_retired":             true, // error code
}

type docSpan struct {
	file     string
	line     int
	text     string
	lineText string
}

// docCodeSpans returns inline code and fenced code lines from skills/ and
// docs/, leaving out docs/records (dated history of earlier trees).
func docCodeSpans(t *testing.T) []docSpan {
	t.Helper()
	var spans []docSpan
	for _, dir := range []string{"skills", "docs"} {
		err := filepath.WalkDir(filepath.Join(docRepoRoot, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && path == filepath.Join(docRepoRoot, "docs", "records") {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".md") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(strings.TrimPrefix(path, docRepoRoot+string(filepath.Separator)))
			fenced := false
			for i, line := range strings.Split(string(body), "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "```") {
					fenced = !fenced
					continue
				}
				if fenced {
					spans = append(spans, docSpan{name, i + 1, trimmed, line})
					continue
				}
				for _, match := range docInlineCode.FindAllStringSubmatch(line, -1) {
					spans = append(spans, docSpan{name, i + 1, strings.TrimSpace(match[1]), line})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return spans
}

// fcCommandWords returns the leading command words, consuming global profile
// options wherever they are interposed among those words.
func fcCommandWords(span string) ([]string, bool) {
	fields := strings.Fields(strings.TrimPrefix(span, "$ "))
	if len(fields) == 0 || (fields[0] != "fc" && !strings.HasSuffix(fields[0], "/fc")) {
		return nil, false
	}
	fields = fields[1:]
	seen := map[string]bool{}
	var words []string
	for len(fields) > 0 {
		flag, value, assigned := strings.Cut(fields[0], "=")
		if flag != "--profile" && flag != "--profiles-file" {
			if len(words) == 0 {
				if fields[0] == "--help" || fields[0] == "-h" {
					return []string{"help"}, len(fields) != 1
				}
				if strings.HasPrefix(fields[0], "-") {
					return nil, true
				}
			}
			if fields[0] == "--help" {
				words = append(words, fields[0])
				fields = fields[1:]
				continue
			}
			if !docWord.MatchString(fields[0]) {
				break
			}
			words = append(words, fields[0])
			fields = fields[1:]
			continue
		}
		if seen[flag] {
			return nil, true
		}
		seen[flag] = true
		fields = fields[1:]
		if !assigned {
			if len(fields) == 0 || strings.HasPrefix(fields[0], "--") {
				return nil, true
			}
			value, fields = fields[0], fields[1:]
		}
		// A quoted example value is still one global option argument.
		if len(value) > 0 && (value[0] == '\'' || value[0] == '"') {
			quote := value[0]
			for len(value) == 1 || value[len(value)-1] != quote {
				if len(fields) == 0 {
					return nil, true
				}
				value += " " + fields[0]
				fields = fields[1:]
			}
			value = value[1 : len(value)-1]
		}
		if value == "" {
			return nil, true
		}
	}
	return words, len(seen) > 0 && len(words) == 0
}

type docRouteSource struct {
	prefix, selector string
	comparison       token.Token
}

// cliCommandPaths reads the route declarations in the actual CLI parsers.
// Case labels and operation-selector comparisons are tied to their group;
// unrelated words in errors, flags and help text are not routes. No command
// is executed and no profile, credential or provider is opened.
func cliCommandPaths(t *testing.T) map[string]bool {
	t.Helper()
	sources := map[string][]docRouteSource{
		"parseInvocation":               {{"", `call.command + " " + call.subcommand`, token.ILLEGAL}},
		"ownerManagementOperation":      {{"", "operation", token.ILLEGAL}},
		"isMutation":                    {{"", `command + " " + operation`, token.ILLEGAL}},
		"parseProjectMap":               {{"", `command + " " + operation`, token.ILLEGAL}},
		"parseProfileSetup":             {{"profile", "command", token.ILLEGAL}},
		"parseHistory":                  {{"history", "operation", token.ILLEGAL}},
		"parsePublication":              {{"publication", "operation", token.ILLEGAL}},
		"parseHealth":                   {{"health", "operation", token.ILLEGAL}},
		"parsePresentation":             {{"presentation", "operation", token.ILLEGAL}},
		"parseNotes":                    {{"notes", "operation", token.ILLEGAL}},
		"parseReview":                   {{"reviews", "call.subcommand", token.EQL}},
		"isReviewQueueChangeCommand":    {{"reviews", "command", token.ILLEGAL}},
		"parseReviewRounds":             {{"reviews rounds", "in.operation", token.ILLEGAL}},
		"parseAdoptionObligations":      {{"reviews obligations", "in.operation", token.ILLEGAL}},
		"parseAdoptionObligationsAdopt": {{"reviews obligations adopt", "args[0]", token.NEQ}},
	}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	add := func(prefix, operation string) {
		path := strings.TrimSpace(prefix + " " + operation)
		for _, field := range strings.Fields(path) {
			if !docWord.MatchString(field) {
				return
			}
		}
		if path != "" {
			routes[path] = true
		}
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, source := range sources[fn.Name.Name] {
				for _, operation := range docRouteValues(fn.Body, source.selector, source.comparison) {
					add(source.prefix, operation)
				}
			}
			// The two top-level dispatchers also declare direct routes in
			// if branches combining one command group with operation(s).
			groupField, opField := "call.command", "call.subcommand"
			if fn.Name.Name == "isMutation" {
				groupField, opField = "command", "operation"
			} else if fn.Name.Name != "parseInvocation" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				branch, ok := n.(*ast.IfStmt)
				if !ok {
					return true
				}
				groups := docRouteValues(branch.Cond, groupField, token.EQL)
				operations := docRouteValues(branch.Cond, opField, token.EQL)
				if len(groups) == 1 {
					for _, operation := range operations {
						add(groups[0], operation)
					}
				}
				// Top-level no-argument commands have their own exact
				// branch; these are not inferred from group names.
				for _, group := range groups {
					if group == "version" || group == "context" || group == "doctor" || group == "help" {
						add("", group)
					}
				}
				return true
			})
			if fn.Name.Name == "parseInvocation" {
				for _, operation := range docRouteValues(fn.Body, "operationArgs[0]", token.EQL) {
					add("reviews rounds", operation)
				}
			}
		}
	}
	return routes
}

func docRouteValues(node ast.Node, selector string, comparison token.Token) []string {
	match := func(expr ast.Expr) bool {
		var rendered bytes.Buffer
		return format.Node(&rendered, token.NewFileSet(), expr) == nil && rendered.String() == selector
	}
	seen := map[string]bool{}
	var values []string
	add := func(expr ast.Expr) {
		if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if value, err := strconv.Unquote(literal.Value); err == nil && !seen[value] {
				seen[value] = true
				values = append(values, value)
			}
		}
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SwitchStmt:
			if n.Tag != nil && match(n.Tag) {
				for _, statement := range n.Body.List {
					for _, value := range statement.(*ast.CaseClause).List {
						add(value)
					}
				}
			}
		case *ast.BinaryExpr:
			if n.Op == comparison && match(n.X) {
				add(n.Y)
			}
		}
		return true
	})
	return values
}

func documentedCLIPath(words []string, routes map[string]bool) bool {
	path := strings.Join(words, " ")
	// Help is a separate local discovery grammar, not every routed path.
	if len(words) > 1 && (words[0] == "help" || words[len(words)-1] == "help" || words[len(words)-1] == "--help") {
		call, ok := parseInvocation(words)
		return ok && (call.operationHelp != "" || call.rounds != nil && call.rounds.operation == "help")
	}
	if routes[path] {
		return true
	}
	// Bare group references describe a family, not a runnable operation.
	// Only a prefix of an actual routed command can be a group reference.
	for route := range routes {
		if strings.HasPrefix(route, path+" ") {
			return true
		}
	}
	return false
}

// The two retained legacy-adoption notices explicitly say this group is
// unavailable. They are not runnable examples and never whitelist a command
// path elsewhere.
func unavailableDocCommand(span docSpan, words []string) bool {
	return strings.Join(words, " ") == "import" &&
		(span.file == "docs/legacy-adoption.md" && strings.Contains(span.lineText, "does not ship an `fc import`") ||
			span.file == "skills/firecontroller-onboard/SKILL.md" && strings.Contains(span.lineText, "no `fc import` CLI"))
}

func mcpDocumentedTools(t *testing.T) map[string]bool {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(docRepoRoot, "docs", "mcp.md"))
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]bool{}
	for _, line := range strings.Split(string(body), "\n") {
		if match := mcpTableRow.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			tools[match[1]] = true
		}
	}
	if len(tools) == 0 {
		t.Fatal("docs/mcp.md has no tool table")
	}
	return tools
}

// documentedToolName accepts a bare tool name or a simple callable example.
func documentedToolName(span string) string {
	if docToolName.MatchString(span) {
		return span
	}
	if match := docToolCall.FindStringSubmatch(span); match != nil {
		return match[1]
	}
	return ""
}

// unknownMCPTool reports whether name is shaped like a tool of this tree
// but is not one, including a single typo in an otherwise exact tool name.
func unknownMCPTool(name string, tools, prefixes, verbs map[string]bool) bool {
	if tools[name] || docToolNameExceptions[name] || !docToolName.MatchString(name) {
		return false
	}
	parts := strings.Split(name, "_")
	last := len(parts) - 1
	if prefixes[parts[0]] && verbs[parts[last]] {
		return true
	}
	for tool := range tools {
		known := strings.Split(tool, "_")
		if len(known) != len(parts) {
			continue
		}
		if strings.Join(parts[1:last], "_") != strings.Join(known[1:last], "_") {
			continue
		}
		if (parts[0] == known[0] && oneToolWordTypo(parts[last], known[last])) ||
			(parts[last] == known[last] && oneToolWordTypo(parts[0], known[0])) {
			return true
		}
	}
	return false
}

// The tool grammar is ASCII. A single typo is one inserted, deleted or
// substituted byte, or one swapped adjacent pair.
func oneToolWordTypo(left, right string) bool {
	if left == right {
		return false
	}
	if len(left) > len(right) {
		left, right = right, left
	}
	if len(right)-len(left) > 1 {
		return false
	}
	i := 0
	for i < len(left) && left[i] == right[i] {
		i++
	}
	if len(left) != len(right) {
		return left[i:] == right[i+1:]
	}
	return left[i+1:] == right[i+1:] ||
		(i+1 < len(left) && left[i] == right[i+1] && left[i+1] == right[i] && left[i+2:] == right[i+2:])
}

func TestDocumentedCommandsAndToolsExist(t *testing.T) {
	cliPaths := cliCommandPaths(t)
	tools := mcpDocumentedTools(t)
	prefixes, verbs := map[string]bool{}, map[string]bool{}
	for tool := range tools {
		parts := strings.Split(tool, "_")
		prefixes[parts[0]] = true
		verbs[parts[len(parts)-1]] = true
	}
	commands, toolNames := 0, 0
	for _, span := range docCodeSpans(t) {
		words, malformed := fcCommandWords(span.text)
		if malformed {
			t.Errorf("%s:%d has malformed fc global options", span.file, span.line)
			continue
		}
		if len(words) > 0 {
			if unavailableDocCommand(span, words) {
				if documentedCLIPath(words, cliPaths) {
					t.Errorf("%s:%d describes an available CLI command as unavailable", span.file, span.line)
				}
				continue
			}
			commands++
			if !documentedCLIPath(words, cliPaths) {
				t.Errorf("%s:%d names `fc %s`, but this tree's CLI has no such command path", span.file, span.line, strings.Join(words, " "))
			}
			continue
		}
		if name := documentedToolName(span.text); name != "" {
			toolNames++
			if unknownMCPTool(name, tools, prefixes, verbs) {
				t.Errorf("%s:%d names MCP tool `%s`, which this tree does not have (docs/mcp.md lists its tools)", span.file, span.line, name)
			}
		}
	}
	if commands == 0 || toolNames == 0 {
		t.Fatalf("found %d fc invocations and %d tool-shaped names; the scan is broken", commands, toolNames)
	}
	t.Logf("checked %d fc invocations and %d tool-shaped names", commands, toolNames)

	for _, test := range []struct {
		span, name string
		unknown    bool
	}{
		{`inbox_list()`, "inbox_list", false},
		{`inbox_list(profile="project-builder")`, "inbox_list", false},
		{`inbox_lsit()`, "inbox_lsit", true},
		{`inbox_lsit(profile="project-builder")`, "inbox_lsit", true},
		{`prefix inbox_list()`, "", false},
	} {
		name := documentedToolName(test.span)
		if name != test.name || unknownMCPTool(name, tools, prefixes, verbs) != test.unknown {
			t.Errorf("documentedToolName(%q) = %q; want name %q and unknown %v", test.span, name, test.name, test.unknown)
		}
	}

	for _, test := range []struct {
		name string
		want bool
	}{
		{"job_read", false},
		{"job_teleport_read", true},
		{"job_reed", true},
		{"jbo_read", true},
		{"job_reaad", true},
		{"jb_read", true},
		{"job_id", false},
		{"inbox_messages", false},
		{"worker_retired", false},
	} {
		known := map[string]bool{"job_read": true}
		if got := unknownMCPTool(test.name, known, map[string]bool{"job": true, "inbox": true}, map[string]bool{"read": true, "messages": true}); got != test.want {
			t.Errorf("unknownMCPTool(%q) = %v, want %v", test.name, got, test.want)
		}
	}
	for _, example := range []string{
		"fc credentials grant --key KEY",
		"fc credentials --profile MANAGER grant --key KEY",
		"fc credentials --profile=MANAGER --profiles-file /private/profiles.json grant --key KEY",
		"fc --profile TARGET_PROJECT_MANAGER credentials grant --key KEY",
		"fc --profiles-file /private/profiles.json --profile=TARGET_PROJECT_MANAGER credentials grant --key KEY",
		"fc --profile TARGET_PROJECT_MANAGER --profiles-file=/private/profiles.json credentials grant --key KEY",
		`fc --profiles-file "/private/path with spaces/profiles.json" --profile TARGET_PROJECT_MANAGER credentials grant --key KEY`,
	} {
		words, malformed := fcCommandWords(example)
		if malformed || strings.Join(words, " ") != "credentials grant" || !documentedCLIPath(words, cliPaths) {
			t.Errorf("fc command extraction/registration failed for %q: %v", example, words)
		}
	}
	for _, example := range []string{"fc --profile", "fc --profile=", "fc --profiles-file --profile MANAGER", "fc --profile MANAGER --profile OTHER jobs read JOB_ID", "fc credentials --profile", "fc --profile MANAGER credentials --profile OTHER grant --key KEY", "fc --unknown jobs read JOB_ID"} {
		if _, malformed := fcCommandWords(example); !malformed {
			t.Errorf("accepted malformed global options in %q", example)
		}
	}
	for _, command := range []string{"fc workers retire WORKER_ID --key KEY", "fc jobs read JOB_ID --include-blockers", "fc help workers retire", "fc workers help", "fc workers retire --help", "fc jobs read --help", "fc reviews rounds --help", "fc reviews rounds read --help"} {
		if words, malformed := fcCommandWords(command); malformed || !documentedCLIPath(words, cliPaths) {
			t.Errorf("missing registered path %q: %v", command, words)
		}
	}
	for _, command := range []string{"fc credentials retire WORKER_ID --key KEY", "fc credentials --profile MANAGER retire WORKER_ID --key KEY", "fc --profiles-file /private/profiles.json credentials --profile MANAGER retire WORKER_ID --key KEY", "fc --profile MANAGER credentials retire WORKER_ID --key KEY", "fc help credentials retire", "fc help jobs read", "fc workers retire help", "fc jobs help", "fc jobs read help"} {
		if words, malformed := fcCommandWords(command); malformed || documentedCLIPath(words, cliPaths) {
			t.Errorf("accepted an unregistered group/operation pair %q: %v", command, words)
		}
	}
}
