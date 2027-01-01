// Package permissions says who may call each classified HTTP route and MCP tool.
package permissions

import "slices"

type Level string

const (
	Public  Level = "public"
	Read    Level = "read"
	Write   Level = "write"
	Manager Level = "manager"
	// InstanceAdmin runs the whole instance, whatever projects it manages.
	InstanceAdmin Level = "instance admin"
)

// Gate names a different way in for a route that a project grant alone doesn't
// describe: its credential or the state of its project matters too.
type Gate uint8

const (
	Standard Gate = iota
	// Identity accepts any current credential and needs no project.
	Identity
	ProjectList
	ProjectCreator
	// ProjectLifecycle also admits a manager of an archived project.
	ProjectLifecycle
	// RetainedRead lets a manager read what an archived project keeps.
	RetainedRead
	// WakeBearer accepts a manager's own bearer, never a browser session.
	WakeBearer
)

// Rule is what a request needs before its handler reads anything. Note states
// what the handler checks beyond that.
type Rule struct {
	Level Level
	Gate  Gate
	Note  string
}

type Route struct {
	Class string
	Rule
}

// HTTP returns the rule for an exact classified ServeMux registration.
func HTTP(pattern string) (Route, bool) {
	rule, ok := httpRoutes[pattern]
	return rule, ok
}

type Tool struct {
	Rule
	// ReadOnly is the MCP annotation. Previewing without side effects can
	// still require a write or management grant on the native route.
	ReadOnly bool
}

// nativeTool shares the registered route's rule when the tool delegates
// the permission decision to that operation.
func nativeTool(pattern string, readOnly bool) Tool {
	route, ok := HTTP(pattern)
	if !ok {
		panic("permissions: missing native route for tool: " + pattern)
	}
	return Tool{Rule: route.Rule, ReadOnly: readOnly}
}

func MCP(name string) (Tool, bool) {
	tool, ok := mcpTools[name]
	return tool, ok
}

func names[T any](entries map[string]T) []string {
	keys := make([]string, 0, len(entries))
	for name := range entries {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	return keys
}

func HTTPPatterns() []string { return names(httpRoutes) }

func MCPNames() []string { return names(mcpTools) }
