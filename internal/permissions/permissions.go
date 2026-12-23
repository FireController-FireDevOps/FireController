// Package permissions holds the authorization rules for FireController's
// classified HTTP routes and MCP tools.
package permissions

import "slices"

type Level string

const (
	Public        Level = "public"
	Read          Level = "read"
	Write         Level = "write"
	Manager       Level = "manager"
	InstanceAdmin Level = "instance admin"
)

// Gate selects a request entry point when the standard project scope does
// not model the route's credential or archived-project requirements.
type Gate uint8

const (
	Standard Gate = iota
	Identity
	ProjectList
	ProjectCreator
	ProjectLifecycle
	WakeBearer
)

// Condition identifies a permission rule evaluated using request arguments or
// database state. Transaction-dependent predicates run in the same snapshot as
// the affected operation.
type Condition uint16

const (
	HostStream Condition = 1 << iota
	Capability
	SelectableCapability
	HealthVisible
	HealthSettings
	InstanceVariable
	InstanceSetting
)

type conditionRule struct {
	condition   Condition
	level       Level
	description string
}

var conditionRules = []conditionRule{
	{HostStream, Manager, "A host query parameter requires a native project-management bearer."},
	{Capability, InstanceAdmin, "Establishing or changing a capability binding requires instance administration."},
	{SelectableCapability, Manager, "For an installed capability marked manager-selectable, project management can authorize a new binding."},
	{HealthVisible, InstanceAdmin, "Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project."},
	{HealthSettings, InstanceAdmin, "Instance administration is checked inside the mutation after project write admission."},
	{InstanceVariable, InstanceAdmin, "An instance-wide operator variable requires instance administration inside the mutation."},
	{InstanceSetting, InstanceAdmin, "An instance-scope write requires instance administration, or management of the operations home project when acting in it, in the mutation and during receipt replay. Only an instance administrator can change the operations home itself. Quiet time accepts an instance administrator or a browser sign-in that manages the operations home project."},
}

// ReviewConfiguration is used by both configuration routes and by the
// transaction that decides whether the provider binding is changing.
func ReviewConfiguration() Rule {
	return Rule{Level: Write, Conditions: Capability | SelectableCapability}
}

type Rule struct {
	Level      Level
	Gate       Gate
	Conditions Condition
	Note       string
}

// Required returns the table's level for the selected, applicable condition.
func (r Rule) Required(condition Condition) Level {
	if !r.Has(condition) {
		return ""
	}
	for _, c := range conditionRules {
		if c.condition == condition {
			return c.level
		}
	}
	return ""
}

func (r Rule) Has(condition Condition) bool {
	return condition != 0 && r.Conditions&condition == condition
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
