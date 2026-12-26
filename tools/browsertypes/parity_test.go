package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/permissions"
)

// These tests hold the rule in docs/product.md: what a person can see or do on
// the website an agent can too, and the reverse. Differences belong in
// parity_exceptions_test.go with a reason. An exception that no longer applies
// also fails, so the list only shrinks as gaps close.

const parityHelp = "Add it to the other side in the same change, or list it in tools/browsertypes/parity_exceptions_test.go with a reason (docs/product.md)."

var repoRoot = filepath.Join("..", "..")

// Fields: each website response type against the agent client's type.
func TestWebsiteAndAgentFieldsMatch(t *testing.T) {
	g := &generator{root: repoRoot, packages: map[string]map[string]typeSpec{}}
	checked := map[string]bool{}
	used := map[string]bool{}
	compare := func(name, pkg, goType, agent string) {
		checked[name] = true
		web, client := jsonFields(t, g, pkg, goType), []string(nil)
		if dir, shared, ok := strings.Cut(agent, "."); ok {
			client = jsonFields(t, g, dir, shared)
		} else {
			client = jsonFields(t, g, "internal/client", agent)
		}
		for _, side := range []struct {
			has, lacks []string
			missing    string
		}{{web, client, "agents"}, {client, web, "website"}} {
			for _, field := range side.has {
				if slices.Contains(side.lacks, field) {
					continue
				}
				key := side.missing + " " + name + "." + field
				if used[key] = true; fieldExceptions[key] == "" {
					t.Errorf("%s: missing for %s. %s", name+"."+field, side.missing, parityHelp)
				}
			}
		}
	}
	for _, r := range roots {
		if strings.HasPrefix(r.TS, "Public") {
			continue // The anonymous public site has its own field allowlist.
		}
		agent, paired := agentTypes[r.TS]
		reason := websiteOnlyTypes[r.TS]
		if paired == (reason != "") {
			t.Errorf("website type %s needs exactly one of: its agent type in agentTypes, or a reason in websiteOnlyTypes. %s", r.TS, parityHelp)
			continue
		}
		checked[r.TS] = true
		if paired {
			compare(r.TS, r.Pkg, r.Go, agent)
		}
	}
	for _, p := range handWrittenPairs {
		compare(p.name, p.pkg, p.goType, p.agent)
	}
	for key := range fieldExceptions {
		if !used[key] {
			t.Errorf("exception %q no longer applies; remove it", key)
		}
	}
	for _, table := range []map[string]string{agentTypes, websiteOnlyTypes} {
		for name := range table {
			if !checked[name] {
				t.Errorf("%s is no longer a website type; remove it", name)
			}
		}
	}
}

// A generated field the website never names is data it receives or could ask
// for but does not show.
func TestWebsiteUsesItsFields(t *testing.T) {
	var source strings.Builder
	for _, pattern := range []string{"*.ts", "*.tsx"} {
		paths, err := filepath.Glob(filepath.Join(repoRoot, "webapp/src", pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if strings.Contains(path, ".test") {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			source.Write(data)
		}
	}
	words := map[string]bool{}
	for _, word := range regexp.MustCompile(`\w+`).FindAllString(source.String(), -1) {
		words[word] = true
	}
	g := &generator{root: repoRoot, packages: map[string]map[string]typeSpec{}}
	unused := map[string]bool{}
	for _, r := range roots {
		for _, field := range jsonFields(t, g, r.Pkg, r.Go) {
			if words[field] {
				continue
			}
			key := r.TS + "." + field
			if unused[key] = true; unshownFields[key] == "" {
				t.Errorf("%s: the website never uses it. %s", key, parityHelp)
			}
		}
	}
	for key := range unshownFields {
		if !unused[key] {
			t.Errorf("exception %q no longer applies; remove it", key)
		}
	}
}

// Routes: each route the website calls against each route the agent client calls.
func TestWebsiteAndAgentRoutesMatch(t *testing.T) {
	web, agent := websiteRoutes(t), agentRoutes(t)
	diff := func(has, lacks map[string]bool, exceptions map[string]string, missing string) {
		used := map[string]bool{}
		for _, route := range sortedKeys(has) {
			if lacks[route] {
				continue
			}
			match := ""
			for key := range exceptions {
				prefix, group := strings.CutSuffix(key, "*")
				if key == route || group && strings.HasPrefix(route, prefix) {
					match = key
				}
			}
			if match == "" {
				t.Errorf("%s: missing for %s. %s", route, missing, parityHelp)
			}
			used[match] = true
		}
		for key := range exceptions {
			if !used[key] {
				t.Errorf("exception %q no longer applies; remove it", key)
			}
		}
	}
	diff(web, agent, websiteOnlyRoutes, "agents")
	for route := range agent {
		if !strings.HasPrefix(route, "GET ") {
			delete(agent, route)
		}
	}
	diff(agent, web, agentOnlyRoutes, "website")
}

// Agents use MCP or the CLI, rarely both, so each client operation needs both.
func TestCLIAndMCPOperationsMatch(t *testing.T) {
	calls := func(dir string) map[string]bool {
		found := map[string]bool{}
		for _, file := range parseDir(t, dir) {
			ast.Inspect(file, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					found[called(call)] = true
				}
				return true
			})
		}
		return found
	}
	cli, mcp := calls("internal/cli"), calls("internal/mcpadapter")
	used := map[string]bool{}
	for _, file := range parseDir(t, "internal/client") {
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || receiver(f) != "Client" || !f.Name.IsExported() {
				continue
			}
			name := f.Name.Name
			// Used by neither: a variant or a host-helper call, not a gap between them.
			if cli[name] == mcp[name] {
				continue
			}
			if used[name] = true; oneSidedOperations[name] == "" {
				t.Errorf("client operation %s: CLI %t, MCP %t. %s", name, cli[name], mcp[name], parityHelp)
			}
		}
	}
	for name := range oneSidedOperations {
		if !used[name] {
			t.Errorf("exception %q no longer applies; remove it", name)
		}
	}
}

// Known gaps stay countable, and every other exception says it is on purpose.
func TestParityExceptionsSayWhy(t *testing.T) {
	for _, table := range []map[string]string{websiteOnlyTypes, fieldExceptions, websiteOnlyRoutes, agentOnlyRoutes, oneSidedOperations, unshownFields} {
		for key, reason := range table {
			if kind, why, _ := strings.Cut(reason, ": "); kind != "gap" && kind != "by design" || why == "" {
				t.Errorf("%q: start the reason with \"gap: \" or \"by design: \"", key)
			}
		}
	}
}

func jsonFields(t *testing.T, g *generator, pkg, name string) []string {
	t.Helper()
	spec, err := g.lookup(pkg, name)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := spec.spec.Type.(*ast.StructType)
	if !ok {
		t.Fatalf("%s.%s is not a struct", pkg, name)
	}
	var out []string
	var walk func(*ast.StructType, scope)
	walk = func(st *ast.StructType, sc scope) {
		for _, f := range st.Fields.List {
			tag, _, skip := jsonTag(f)
			if skip {
				continue
			}
			if len(f.Names) == 0 && tag == "" {
				expr := f.Type
				if star, ok := expr.(*ast.StarExpr); ok {
					expr = star.X
				}
				inner, innerScope, err := g.embeddedStruct(expr, sc)
				if err != nil {
					t.Fatal(err)
				}
				walk(inner, innerScope)
				continue
			}
			if tag != "" && (len(f.Names) == 0 || f.Names[0].IsExported()) {
				out = append(out, tag)
			}
		}
	}
	walk(st, scope{pkg: spec.pkg, imports: spec.imports})
	return out
}

func parseDir(t *testing.T, dir string) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	return files
}

func receiver(f *ast.FuncDecl) string {
	if f.Recv == nil || len(f.Recv.List) != 1 {
		return ""
	}
	return strings.TrimPrefix(typeName(f.Recv.List[0].Type), "*")
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

const projectPrefix = "/api/v1/projects/{project_id}"

// registered returns the project routes a called path can reach. A "{}" segment
// is a value: it fills a route parameter, or, only when no route fits that way,
// a fixed word, which is reported as dynamic because the call does not say which.
func registered(method, path string) (routes []string, dynamic bool) {
	want := strings.Split(path, "/")
	var fills []string
	for _, pattern := range permissions.HTTPPatterns() {
		m, full, ok := strings.Cut(pattern, " ")
		rest, inProject := strings.CutPrefix(full, projectPrefix)
		if !ok || !inProject || m != method {
			continue
		}
		rest = strings.TrimPrefix(rest, "/")
		have := strings.Split(rest, "/")
		if len(have) != len(want) {
			continue
		}
		match, exact := true, true
		for i := range have {
			value := want[i] == "{}"
			if strings.HasPrefix(have[i], "{") {
				match = match && value
				continue
			}
			match = match && (value || want[i] == have[i])
			exact = exact && !value
		}
		switch {
		case match && exact:
			routes = append(routes, method+" "+rest)
		case match:
			fills = append(fills, method+" "+rest)
		}
	}
	if len(routes) == 0 && len(fills) > 0 {
		return fills, true
	}
	return routes, false
}

var (
	webCall     = regexp.MustCompile("projectRoute\\((?:'([^']*)'|`((?:[^`$]|\\$\\{[^}]*\\})*)`|(\\w+ \\? '[^']*' : '[^']*'))\\)")
	webValue    = regexp.MustCompile(`\$\{([^}]*)\}`)
	webChoice   = regexp.MustCompile(`\? '([^']*)' : '([^']*)'`)
	webMutation = regexp.MustCompile(`'(POST|PUT|PATCH|DELETE)'`)
)

func websiteRoutes(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "webapp/src/api.ts"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	calls := webCall.FindAllStringSubmatchIndex(source, -1)
	// The declaration and suffix-free prefix checks are the only other uses.
	if total := strings.Count(source, "projectRoute(") - 1; len(calls) != total {
		t.Fatalf("read %d of %d projectRoute calls in api.ts; use a plain string or template literal", len(calls), total)
	}
	out := map[string]bool{}
	for i, call := range calls {
		path := ""
		for group := 1; group <= 3; group++ {
			if call[2*group] >= 0 {
				path = source[call[2*group]:call[2*group+1]]
			}
		}
		if call[6] >= 0 {
			path = "${" + path + "}"
		}
		// The method literal follows the path inside the same request call.
		end := len(source)
		if i+1 < len(calls) {
			end = calls[i+1][0]
		}
		if next := strings.Index(source[call[1]:end], "\n  async "); next >= 0 {
			end = call[1] + next
		}
		method := "GET"
		if m := webMutation.FindStringSubmatch(source[call[1]:end]); m != nil {
			method = m[1]
		}
		paths := []string{path}
		if choice := webChoice.FindStringSubmatch(path); choice != nil {
			paths = nil
			for _, value := range choice[1:] {
				paths = append(paths, webValue.ReplaceAllStringFunc(path, func(part string) string {
					if webChoice.MatchString(part) {
						return value
					}
					return part
				}))
			}
		}
		for _, p := range paths {
			p = webValue.ReplaceAllString(p, "{}")
			routes, dynamic := registered(method, p)
			if (len(routes) == 0 || dynamic) && !slices.Contains(websitePrefixes, p) {
				t.Errorf("website call %s %q does not name its route; use a plain string or template literal", method, p)
			}
			for _, route := range routes {
				out[route] = true
			}
		}
	}
	return out
}

// agentRoutes reads projectPath calls. A helper that only returns projectPath
// with extra parts is followed to its callers.
func agentRoutes(t *testing.T) map[string]bool {
	t.Helper()
	var funcs []*ast.FuncDecl
	for _, file := range parseDir(t, "internal/client") {
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Body != nil {
				funcs = append(funcs, f)
			}
		}
	}
	helpers := map[string][]string{"projectPath": {}}
	for _, f := range funcs {
		if f.Name.Name == "projectPath" || len(f.Body.List) != 1 {
			continue
		}
		ret, ok := f.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		if call, ok := ret.Results[0].(*ast.CallExpr); ok && called(call) == "projectPath" {
			helpers[f.Name.Name] = pathParts(call)
		}
	}
	out, usedDynamic := map[string]bool{}, map[string]bool{}
	for _, f := range funcs {
		if _, helper := helpers[f.Name.Name]; helper {
			continue
		}
		paths, methods := map[string]bool{}, map[string]bool{}
		ast.Inspect(f.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				name := called(n)
				if name == "get" {
					methods["GET"] = true
				}
				if base, ok := helpers[name]; ok {
					parts := slices.Clone(base)
					if name == "projectPath" || strings.HasSuffix(strings.Join(base, "/"), "...") {
						parts = append(slices.DeleteFunc(parts, func(p string) bool { return p == "..." }), helperParts(n, base)...)
					}
					paths[strings.Join(parts, "/")] = true
				}
			case *ast.SelectorExpr:
				if m, ok := strings.CutPrefix(n.Sel.Name, "Method"); ok && typeName(n.X) == "http" {
					methods[strings.ToUpper(m)] = true
				}
			case *ast.BasicLit:
				if v, _ := strconv.Unquote(n.Value); v == "GET" {
					methods[v] = true
				}
			}
			return true
		})
		name := f.Name.Name
		if fixed, ok := dynamicAgentPaths[name]; ok && len(paths) > 0 {
			usedDynamic[name] = true
			for _, route := range fixed {
				method, path, _ := strings.Cut(route, " ")
				routes, dynamic := registered(method, path)
				if len(routes) != 1 || dynamic {
					t.Errorf("dynamicAgentPaths %s: %q is not one registered route", name, route)
					continue
				}
				out[routes[0]] = true
			}
			continue
		}
		for path := range paths {
			matched := false
			for method := range methods {
				routes, dynamic := registered(method, path)
				if dynamic {
					t.Errorf("client %s builds %s %q from values; list its routes in dynamicAgentPaths", name, method, path)
				}
				for _, route := range routes {
					matched, out[route] = true, true
				}
			}
			if !matched {
				t.Errorf("client %s path %q (%v) matches no registered route; list its routes in dynamicAgentPaths", name, path, sortedKeys(methods))
			}
		}
	}
	for name := range dynamicAgentPaths {
		if !usedDynamic[name] {
			t.Errorf("dynamicAgentPaths %q no longer applies; remove it", name)
		}
	}
	return out
}

func called(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

func literalPart(expr ast.Expr) string {
	if lit, ok := expr.(*ast.BasicLit); ok {
		if value, err := strconv.Unquote(lit.Value); err == nil {
			return value
		}
	}
	return "{}"
}

// pathParts reads projectPath("a", id) or projectPath(append([]string{"a"}, parts...)...).
func pathParts(call *ast.CallExpr) []string {
	args, variadic := call.Args, false
	if len(args) == 1 && call.Ellipsis.IsValid() {
		if inner, ok := args[0].(*ast.CallExpr); ok && called(inner) == "append" {
			if list, ok := inner.Args[0].(*ast.CompositeLit); ok {
				args, variadic = list.Elts, true
			}
		}
	}
	parts := []string{}
	for _, arg := range args {
		parts = append(parts, literalPart(arg))
	}
	if variadic {
		parts = append(parts, "...")
	}
	return parts
}

// helperParts are the parts a caller adds. A helper's leading parameters fill
// its own "{}" parts, so only the rest extend the path.
func helperParts(call *ast.CallExpr, base []string) []string {
	parts := pathParts(call)
	own := 0
	for _, part := range base {
		if part == "{}" {
			own++
		}
	}
	return parts[min(own, len(parts)):]
}
