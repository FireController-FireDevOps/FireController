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

	"github.com/FireController-FireDevOps/FireController/internal/removed"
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
	"coordination_import_records":  true, // retained storage table
	"coordination_import_messages": true,
	"coordination_import_state":    true,
	"coordination_import_batches":  true,
	"tracking_items":               true,
	"tracking_milestones":          true,
	"tracking_item_links":          true,
	"history_collection_seen":      true,
	"inbox_messages":               true,
	"tracking_item_history":        true,
	"tracking_milestone_history":   true,
	"worker_retired":               true, // error code
	"feature_removed":              true, // error code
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
			rel, err := filepath.Rel(docRepoRoot, path)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(rel)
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

// fcCommandArgs tokenizes one documented shell line. It recognizes quoting
// and escaped characters, but never expands variables or executes shell code.
// Command and option validation belongs to the real CLI parser.
func fcCommandArgs(span string) (args []string, command, malformed bool) {
	span = strings.TrimSpace(strings.TrimPrefix(span, "$ "))
	first, rest, _ := strings.Cut(span, " ")
	if first != "fc" && !strings.HasSuffix(first, "/fc") {
		// Tabs also separate an executable from its arguments.
		fields := strings.Fields(span)
		if len(fields) == 0 || (fields[0] != "fc" && !strings.HasSuffix(fields[0], "/fc")) {
			return nil, false, false
		}
		rest = strings.TrimSpace(strings.TrimPrefix(span, fields[0]))
	}
	var word strings.Builder
	var quote rune
	started, escaped := false, false
	flush := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	for _, ch := range rest {
		switch {
		case escaped:
			word.WriteRune(ch)
			escaped = false
		case ch == '\\' && quote != '\'':
			started, escaped = true, true
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				word.WriteRune(ch)
			}
		case ch == '\'' || ch == '"':
			started, quote = true, ch
		case ch == ' ' || ch == '\t':
			flush()
		default:
			started = true
			word.WriteRune(ch)
		}
	}
	if quote != 0 {
		return nil, true, true
	}
	if escaped {
		// A terminal backslash denotes a documented continuation line.
		word.WriteRune('\\')
	}
	flush()
	return args, true, false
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
		"parseCoordinationImport":       {{"import", "call.subcommand", token.ILLEGAL}},
		"parseMapImport":                {{"map", "operation", token.ILLEGAL}},
		"parseProjectMap":               {{"", `command + " " + operation`, token.ILLEGAL}},
		"parseProfileSetup":             {{"profile", "command", token.ILLEGAL}},
		"parseHistory":                  {{"history", "operation", token.ILLEGAL}},
		"parsePublication":              {{"publication", "operation", token.ILLEGAL}},
		"parseHealth":                   {{"health", "operation", token.ILLEGAL}},
		"parsePresentation":             {{"presentation", "operation", token.ILLEGAL}},
		"parseNotes":                    {{"notes", "operation", token.ILLEGAL}},
		"parseSearch":                   {{"search", "operation", token.ILLEGAL}},
		"parseRoles":                    {{"roles", "operation", token.ILLEGAL}},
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
			command, subcommand, _ := strings.Cut(path, " ")
			if _, gone := removed.Command(command, subcommand); !gone {
				routes[path] = true
			}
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

// Template arguments may be symbolic IDs, optional grammar, or a shell
// continuation. They are not complete runnable examples. In that case only
// verify their exact routed command name, not invented argument values.
var docTemplateArg = regexp.MustCompile(`(^|[:=/])[A-Z][A-Z0-9_]*($|[:/])`)

// nativeDocumentedPathArgs adapts only explicit file-path option examples to
// the host's absolute-path grammar. POSIX docs use /private/... even when the
// test runs on Windows. The production parser and non-path arguments are unchanged.
func nativeDocumentedPathArgs(args []string) ([]string, bool) {
	native := append([]string(nil), args...)
	for i := 0; i < len(native); i++ {
		if native[i] == "--" {
			break
		}
		flag, value, assigned := strings.Cut(native[i], "=")
		switch flag {
		case "--file", "--output", "--executable", "--credential-file", "--profiles-file", "--body-file":
		default:
			continue
		}
		if !assigned {
			if i+1 >= len(native) || strings.HasPrefix(native[i+1], "--") {
				continue
			}
			value = native[i+1]
		}
		if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || filepath.IsAbs(value) {
			continue
		}
		absolute, err := filepath.Abs(filepath.FromSlash(value))
		if err != nil || !filepath.IsAbs(absolute) {
			return nil, false
		}
		if assigned {
			native[i] = flag + "=" + absolute
		} else {
			i++
			native[i] = absolute
		}
	}
	return native, true
}

func documentedCLIInvocation(args []string, routes map[string]bool) bool {
	call, parsed := parseInvocation(args)
	if !parsed {
		native, qualified := nativeDocumentedPathArgs(args)
		if !qualified {
			return false
		}
		call, parsed = parseInvocation(native)
	}
	options, remaining, valid := splitInvocationOptions(args)
	if !valid || len(remaining) == 0 {
		return false
	}
	// RunContext refuses retired features before the compatibility parser;
	// its retained fixtures may still parse complete old invocations.
	words := remaining
	if len(words) > 1 && (words[0] == "help" || words[0] == "--help" || words[0] == "-h") {
		words = words[1:]
	}
	command, subcommand := words[0], ""
	if len(words) > 1 {
		subcommand = words[1]
	}
	if _, gone := removed.Command(command, subcommand); gone {
		return false
	}
	// RunContext rejects profile options for the local version command even
	// though parseInvocation recognizes that command's argument shape.
	if remaining[0] == "version" && (options.hasProfile || options.hasProfilesFile) {
		return false
	}
	// Help examples must match actual local help, even if the parser
	// otherwise accepts "help" as a resource identity (e.g. jobs read help).
	n := 0
	for n < len(remaining) && docWord.MatchString(remaining[n]) {
		n++
	}
	help := remaining[0] == "help" || (n > 0 && remaining[n-1] == "help") ||
		(n < len(remaining) && (remaining[n] == "--help" || remaining[n] == "-h"))
	if help {
		return parsed && (call.command == "help" && len(remaining) == 1 || call.operationHelp != "" || call.rounds != nil && call.rounds.operation == "help")
	}
	if parsed {
		return true
	}
	// Do not fall back from invalid help in a template or option tail.
	for _, arg := range remaining[n:] {
		if arg == "--help" || arg == "-h" {
			return false
		}
	}
	if n == 0 {
		return false
	}
	path := strings.Join(remaining[:n], " ")
	if n == len(remaining) {
		if routes[path] {
			return true
		}
		// Bare group references describe a family, not an invocation.
		for route := range routes {
			if strings.HasPrefix(route, path+" ") {
				return true
			}
		}
		return false
	}
	if !routes[path] {
		return false
	}
	for _, arg := range remaining[n:] {
		if docTemplateArg.MatchString(arg) || strings.HasPrefix(arg, "[") ||
			strings.Contains(arg, "|") || arg == "\\" || strings.Contains(arg, "$") {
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

// unknownDocumentedMCPTool requires exact registration for explicit calls.
// Bare identifiers still need conservative heuristics to avoid treating fields
// and storage names as tools.
func unknownDocumentedMCPTool(span, name string, tools, prefixes, verbs map[string]bool) bool {
	if docToolCall.MatchString(span) {
		return !tools[name]
	}
	if _, gone := removed.Tool(name); gone && !docToolNameExceptions[name] {
		return true
	}
	return unknownMCPTool(name, tools, prefixes, verbs)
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

func TestDocumentedRetiredInvocationsAreUnavailable(t *testing.T) {
	routes := cliCommandPaths(t)
	for _, example := range []string{
		"fc import state",
		"fc --profile manager import state",
		"fc import",
		"fc import state --help",
		"fc help import state",
		"fc --help import state",
		"fc -h import state",
		"fc map import-preview --file /private/import.json",
		"fc map import-apply --file FILE --key KEY",
		"fc history collect --pull 4 --key k",
		"fc items list",
		"fc milestones --help",
	} {
		args, command, malformed := fcCommandArgs(example)
		if !command || malformed {
			t.Fatalf("bad test invocation %q", example)
		}
		var out, diag bytes.Buffer
		if code := Run(args, nil, &out, &diag); code != ExitUsage || !strings.Contains(diag.String(), removed.Code) {
			t.Fatalf("retired invocation %q: code=%d stdout=%q stderr=%q", example, code, out.String(), diag.String())
		}
		if documentedCLIInvocation(args, routes) {
			t.Errorf("documented retired invocation %q was accepted", example)
		}
	}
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
		args, command, malformed := fcCommandArgs(span.text)
		if malformed {
			t.Errorf("%s:%d has malformed fc example quoting", span.file, span.line)
			continue
		}
		if command && len(args) > 0 {
			if unavailableDocCommand(span, args) {
				if documentedCLIInvocation(args, cliPaths) {
					t.Errorf("%s:%d describes an available CLI command as unavailable", span.file, span.line)
				}
				continue
			}
			commands++
			if !documentedCLIInvocation(args, cliPaths) {
				t.Errorf("%s:%d names invalid fc command or arguments: %s", span.file, span.line, span.text)
			}
			continue
		}
		if name := documentedToolName(span.text); name != "" {
			toolNames++
			if unknownDocumentedMCPTool(span.text, name, tools, prefixes, verbs) {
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
		if name != test.name || unknownDocumentedMCPTool(test.span, name, tools, prefixes, verbs) != test.unknown {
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
	for _, test := range []struct {
		span string
		want bool
	}{
		{"job_read()", false},
		{"job_teleport()", true},
		{"job_teleport(id=JOB_ID)", true},
		{"inbox_messages()", true},
		{"job_teleport", false},
		{"job_id", false},
		{"inbox_messages", false},
	} {
		name := documentedToolName(test.span)
		known := map[string]bool{"job_read": true}
		if got := unknownDocumentedMCPTool(test.span, name, known, map[string]bool{"job": true}, map[string]bool{"read": true}); got != test.want {
			t.Errorf("unknownDocumentedMCPTool(%q) = %v, want %v", test.span, got, test.want)
		}
	}
	// Tokenization and parser checks have distinct roles: fully concrete
	// examples must pass parseInvocation, while named partial paths and
	// templates explicitly test the limited documentation fallback.
	fixtureDir := t.TempDir()
	grantPath := strconv.Quote(filepath.ToSlash(filepath.Join(fixtureDir, "worker.token")))
	profilePath := strconv.Quote(filepath.ToSlash(filepath.Join(fixtureDir, "profiles.json")))
	spacedProfilePath := strconv.Quote(filepath.ToSlash(filepath.Join(fixtureDir, "path with spaces", "profiles.json")))
	grant := " grant --credential-file " + grantPath + " --permission read --key retained-key"
	for _, test := range []struct {
		span string
		want bool
	}{
		{"fc credentials" + grant, true},
		{"fc credentials --profile manager" + grant, true},
		{"fc credentials --profile=manager --profiles-file " + profilePath + grant, true},
		{"fc --profile manager credentials" + grant, true},
		{"fc --profiles-file " + profilePath + " --profile=manager credentials" + grant, true},
		{"fc --profile manager --profiles-file=" + profilePath + " credentials" + grant, true},
		{"fc --profiles-file " + spacedProfilePath + " --profile manager credentials" + grant, true},
		{"fc --profile", false},
		{"fc --profile=", false},
		{"fc --profiles-file --profile manager", false},
		{"fc --profile manager --profile other jobs read job-id", false},
		{"fc credentials --profile", false},
		{"fc --profile manager credentials --profile other" + grant, false},
		{"fc --unknown jobs read job-id", false},
		{"fc credentials --unknown" + grant, false},
		{"fc credentials retire worker-id --key retained-key", false},
		{"fc credentials --profile manager retire worker-id --key retained-key", false},
		{"fc --profiles-file /private/profiles.json credentials --profile manager retire worker-id --key retained-key", false},
		{"fc --profile manager credentials retire worker-id --key retained-key", false},
		{"fc help workers retire", true},
		{"fc workers help", true},
		{"fc workers retire --help", true},
		{"fc jobs read --help", true},
		{"fc jobs read job-id --include-blockers", true},
		{"fc workers retire worker-id --key retained-key", true},
		{"fc reviews rounds --help", true},
		{"fc reviews rounds read --help", true},
		{"fc help credentials retire", false},
		{"fc help jobs read", true},
		{"fc workers retire help", false},
		{"fc jobs help", true},
	} {
		args, command, malformed := fcCommandArgs(test.span)
		_, parsed := parseInvocation(args)
		if !command || malformed || parsed != test.want || documentedCLIInvocation(args, cliPaths) != test.want {
			t.Errorf("documented invocation %q: parser=%v, want %v", test.span, parsed, test.want)
		}
	}
	for _, test := range []struct {
		span string
		want bool
	}{
		{"fc version", true},
		{"fc --profile manager version", false},
		{"fc version --profile=manager", false},
		{"fc --profiles-file " + profilePath + " version", false},
		{"fc version --profiles-file=" + profilePath, false},
		{"fc jobs", true},
		{"fc jobs read", true},
		{"fc jobs read JOB_ID --include-blockers", true},
		{"fc reviews rounds read --pr NUMBER --channel cli", true},
		{"fc jobs typo", false},
		{"fc credentials retire WORKER_ID --key KEY", false},
		{"fc credentials --unknown grant --key KEY", false},
		{"fc jobs read --bogus", false},
		{"fc jobs read --help JOB_ID", false},
		{"fc jobs read help", false},
		{"fc --profile manager --profile OTHER jobs read JOB_ID", false},
	} {
		args, command, malformed := fcCommandArgs(test.span)
		if !command || malformed || documentedCLIInvocation(args, cliPaths) != test.want {
			t.Errorf("documented path/template %q: want %v", test.span, test.want)
		}
	}
	for _, test := range []struct {
		span string
		want bool
	}{
		{"fc reviews obligations adopt preview --file /private/obligations.json", true},
		{"fc reviews obligations adopt preview --file=/private/obligations.json", true},
		{"fc reviews obligations adopt preview --file relative.json", false},
		{"fc reviews obligations adopt preview --file", false},
	} {
		args, command, malformed := fcCommandArgs(test.span)
		native, qualified := nativeDocumentedPathArgs(args)
		_, parsed := parseInvocation(native)
		if !command || malformed || !qualified || parsed != test.want || documentedCLIInvocation(args, cliPaths) != test.want {
			t.Errorf("documented path example %q: parser=%v, want %v", test.span, parsed, test.want)
		}
	}
	original := []string{"jobs", "update", "job-id", "--progress", "/private/verbatim",
		"--file", "/private/input.json", "--profiles-file=/private/profiles.json"}
	native, qualified := nativeDocumentedPathArgs(original)
	if !qualified || !filepath.IsAbs(native[6]) || !filepath.IsAbs(strings.TrimPrefix(native[7], "--profiles-file=")) ||
		native[4] != original[4] || original[6] != "/private/input.json" ||
		original[7] != "--profiles-file=/private/profiles.json" {
		t.Errorf("documented file path adaptation changed non-path input or original args: %v", native)
	}
	if _, _, malformed := fcCommandArgs("fc --profiles-file \"unterminated"); !malformed {
		t.Error("accepted unterminated documentation argument")
	}
}
