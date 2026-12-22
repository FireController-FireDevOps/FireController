package cli

import (
	"go/ast"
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
// unchanged into any slice. The CLI registry is every word of every string
// literal in this package's non-test sources (a command name the parser never
// mentions cannot be routed). The MCP registry is the docs/mcp.md tool table,
// which mcpadapter's inventory test pins to SDK discovery.

const docRepoRoot = "../.."

var (
	docInlineCode = regexp.MustCompile("`([^`\n]+)`")
	docWord       = regexp.MustCompile(`^[a-z][a-z-]*$`)
	docToolName   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)
	mcpTableRow   = regexp.MustCompile("^\\| `([a-z][a-z0-9_]*)` \\|")
)

// Identifiers shaped like tool names that are storage tables, not tools.
var docToolNameExceptions = map[string]bool{
	"inbox_messages":             true,
	"tracking_item_history":      true,
	"tracking_milestone_history": true,
}

type docSpan struct {
	file string
	line int
	text string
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
					spans = append(spans, docSpan{name, i + 1, trimmed})
					continue
				}
				for _, match := range docInlineCode.FindAllStringSubmatch(line, -1) {
					spans = append(spans, docSpan{name, i + 1, strings.TrimSpace(match[1])})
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

// fcCommandWords returns the leading command words of an `fc` invocation:
// lowercase words up to the first flag, placeholder or value.
func fcCommandWords(span string) []string {
	fields := strings.Fields(strings.TrimPrefix(span, "$ "))
	if len(fields) == 0 || (fields[0] != "fc" && !strings.HasSuffix(fields[0], "/fc")) {
		return nil
	}
	var words []string
	for _, field := range fields[1:] {
		if !docWord.MatchString(field) {
			break
		}
		words = append(words, field)
	}
	return words
}

// cliSourceWords collects every space-separated word of every string literal
// in this package's non-test Go sources.
func cliSourceWords(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	words := map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if value, err := strconv.Unquote(lit.Value); err == nil {
					for _, word := range strings.Fields(value) {
						words[word] = true
					}
				}
			}
			return true
		})
	}
	return words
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

// unknownMCPTool reports whether name is shaped like a tool of this tree
// (a known tool prefix and verb) but is not one.
func unknownMCPTool(name string, tools, prefixes, verbs map[string]bool) bool {
	if tools[name] || docToolNameExceptions[name] || !docToolName.MatchString(name) {
		return false
	}
	parts := strings.Split(name, "_")
	return prefixes[parts[0]] && verbs[parts[len(parts)-1]]
}

func TestDocumentedCommandsAndToolsExist(t *testing.T) {
	cliWords := cliSourceWords(t)
	tools := mcpDocumentedTools(t)
	prefixes, verbs := map[string]bool{}, map[string]bool{}
	for tool := range tools {
		parts := strings.Split(tool, "_")
		prefixes[parts[0]] = true
		verbs[parts[len(parts)-1]] = true
	}
	commands, toolNames := 0, 0
	for _, span := range docCodeSpans(t) {
		if words := fcCommandWords(span.text); len(words) > 0 {
			commands++
			for _, word := range words {
				if word != "help" && !cliWords[word] {
					t.Errorf("%s:%d names `fc %s`, but this tree's CLI has no %q command", span.file, span.line, strings.Join(words, " "), word)
					break
				}
			}
			continue
		}
		if docToolName.MatchString(span.text) {
			toolNames++
			if unknownMCPTool(span.text, tools, prefixes, verbs) {
				t.Errorf("%s:%d names MCP tool `%s`, which this tree does not have (docs/mcp.md lists its tools)", span.file, span.line, span.text)
			}
		}
	}
	if commands == 0 || toolNames == 0 {
		t.Fatalf("found %d fc invocations and %d tool-shaped names; the scan is broken", commands, toolNames)
	}
	t.Logf("checked %d fc invocations and %d tool-shaped names", commands, toolNames)

	for _, test := range []struct {
		name string
		want bool
	}{
		{"job_read", false},
		{"job_teleport_read", true},
		{"job_id", false},
		{"inbox_messages", false},
	} {
		known := map[string]bool{"job_read": true}
		if got := unknownMCPTool(test.name, known, map[string]bool{"job": true, "inbox": true}, map[string]bool{"read": true, "messages": true}); got != test.want {
			t.Errorf("unknownMCPTool(%q) = %v, want %v", test.name, got, test.want)
		}
	}
	if words := fcCommandWords("fc jobs read JOB_ID --include-blockers"); strings.Join(words, " ") != "jobs read" {
		t.Errorf("fcCommandWords = %v", words)
	}
}
