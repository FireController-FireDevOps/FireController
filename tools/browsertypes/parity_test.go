package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// Compare the real service response structs to the independent Go client
// contracts for the shared current reads. This deliberately does not classify
// browser-only routes as missing agent routes or invent future endpoints.
func TestCurrentSharedResponseFields(t *testing.T) {
	pairs := []struct{ ts, pkg, server, client string }{
		{"Project", "internal/server", "projectValue", "ProjectSummary"},
		{"JobChange", "internal/jobs", "Change", "JobChange"},
		{"JobChanges", "internal/jobs", "Changes", "JobChanges"},
		{"SearchCounts", "internal/search", "Counts", "SearchCounts"},
		{"SearchItem", "internal/search", "Item", "SearchItem"},
		{"SearchResults", "internal/search", "Results", "SearchResults"},

		{"Worker", "internal/server", "workerValue", "Worker"},
		{"JobSummary", "internal/jobs", "compactJob", "JobSummary"},
		{"JobProgress", "internal/jobs", "progress", "Progress"},
		{"ChecklistItem", "internal/jobs", "checklistItem", "ChecklistItem"},
		{"JobChecklist", "internal/jobs", "checklistResponse", "Checklist"},
		{"NoteSummary", "internal/jobs", "noteSummary", "NoteSummary"},
		{"Note", "internal/jobs", "note", "Note"},
		{"NoteRevision", "internal/jobs", "noteRevision", "NoteRevision"},
		{"NoteHistorySummary", "internal/jobs", "noteHistorySummary", "NoteHistorySummary"},
		{"ProjectMapPhase", "internal/projectmap", "Phase", "ProjectMapPhase"},
		{"ProjectMapLink", "internal/projectmap", "Link", "ProjectMapLink"},
		{"ProjectMapSummary", "internal/projectmap", "Summary", "ProjectMapSummary"},
		{"ProjectMapEntry", "internal/projectmap", "Entry", "ProjectMapEntry"},
		{"ProjectMapHistorySummary", "internal/projectmap", "HistorySummary", "ProjectMapHistorySummary"},
		{"ProjectMapRevision", "internal/projectmap", "Revision", "ProjectMapRevision"},
		{"JobWorkstream", "internal/projectmap", "JobWorkstream", "JobWorkstream"},
		{"JobWorkstreamHistoryEntry", "internal/projectmap", "JobWorkstreamHistory", "JobWorkstreamHistoryEntry"},
	}
	g := &generator{root: filepath.Join("..", ".."), packages: map[string]map[string]typeSpec{}, byGo: map[string]root{}, decls: map[string]*decl{}, usedExt: map[string]external{}}
	for _, r := range roots {
		g.byGo[r.Pkg+"."+r.Go] = r
	}
	for _, p := range pairs {
		g.byGo["internal/client."+p.client] = root{TS: p.ts, Pkg: "internal/client", Go: p.client}
	}
	fields := func(t *testing.T, pkg, name string) map[string]string {
		spec, err := g.lookup(pkg, name)
		if err != nil {
			t.Fatal(err)
		}
		st, ok := spec.spec.Type.(*ast.StructType)
		if !ok {
			t.Fatalf("%s.%s is not a struct", pkg, name)
		}
		values, err := g.structFields(st, scope{pkg: pkg, imports: spec.imports, params: map[string]*typ{}}, pkg+"."+name)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, f := range values {
			code := shapeCode(f.t)
			if f.nullable {
				code = "~" + code
			}
			if f.optional {
				code = "?" + code
			}
			out[f.name] = code
		}
		return out
	}
	for _, p := range pairs {
		t.Run(p.ts, func(t *testing.T) {
			a, b := fields(t, p.pkg, p.server), fields(t, "internal/client", p.client)
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("server and agent response fields differ: server=%v agent=%v", a, b)
			}
		})
	}
}

// Browser-session operations must remain private. The production daemon's
// TestDaemonRouteIndex separately verifies that private routes never advertise.
func TestBrowserSessionRouteRegistrationsStayPrivate(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "internal", "server", "server.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]int{
		"POST /api/v1/projects/{project_id}/browser-session":        0,
		"GET /api/v1/projects/{project_id}/browser-session":         0,
		"POST /api/v1/projects/{project_id}/browser-session/renew":  0,
		"POST /api/v1/projects/{project_id}/browser-session/switch": 0,
		"DELETE /api/v1/projects/{project_id}/browser-session":      0,
	}
	ast.Inspect(file, func(node ast.Node) bool {
		c, ok := node.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		lit, ok := c.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		path, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if _, ok := expected[path]; !ok {
			return true
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HandleFunc" {
			t.Errorf("unexpected route call for %s", path)
			return true
		}
		wrapper, ok := sel.X.(*ast.CallExpr)
		if !ok {
			t.Errorf("route %s not private", path)
			return true
		}
		private, ok := wrapper.Fun.(*ast.SelectorExpr)
		if !ok || private.Sel.Name != "Private" {
			t.Errorf("route %s not private", path)
			return true
		}
		owner, ok := private.X.(*ast.Ident)
		if !ok || owner.Name != "apiroutes" {
			t.Errorf("route %s not registered through apiroutes.Private", path)
			return true
		}
		expected[path]++
		return true
	})
	for path, count := range expected {
		if count != 1 {
			t.Errorf("private route %s registered %d times", path, count)
		}
	}
}
