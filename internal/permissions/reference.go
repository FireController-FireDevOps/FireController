package permissions

import (
	"fmt"
	"strings"
)

//go:generate go run ./cmd/reference -output ../../docs/permissions.md

// Reference generates the user-facing permission reference from the runtime table.
func Reference() string {
	var out strings.Builder
	out.WriteString(`# Permission reference

Generated from [the permission table](../internal/permissions/table.go). Regenerate with ` + "`go generate ./internal/permissions`" + `.

The base level is the admission requirement. Any additional rule in the last column also applies in the circumstances it describes. An authenticated request may still require a bound worker, a valid resource selector or a supported transport. The [local API](local-api.md) and [remote MCP](remote-mcp.md) describe those contracts.

- **Public** requires no FireController project grant. Protocol-specific proof or transport authentication may still apply.
- **Read**, **write** and **manager** denote native project grants unless the row specifies a different boundary. Management includes read and write for that project.
- **Instance admin** applies to the instance operator, independently of any project-management grant.

## HTTP routes

These rows cover classified Client, Private and Public registrations, including optional routes. A methodless pattern delegates method admission to its protocol handler. The [route index](local-api.md) advertises only eligible client and public routes.

| Pattern | Classification | Base | Additional requirements |
| --- | --- | --- | --- |
`)
	for _, pattern := range HTTPPatterns() {
		route := httpRoutes[pattern]
		fmt.Fprintf(&out, "| `%s` | %s | %s | %s|\n", pattern, route.Class, route.Level, tableRequirements(route.Rule))
	}
	out.WriteString(`
## MCP tools

Tools that call the service inherit native authorization. The MCP read-only annotation describes side effects. A read-only preview may still require write or manager access.

| Tool | Base | Additional requirements |
| --- | --- | --- |
`)
	for _, name := range MCPNames() {
		tool := mcpTools[name]
		fmt.Fprintf(&out, "| `%s` | %s | %s|\n", name, tool.Level, tableRequirements(tool.Rule))
	}
	return out.String()
}

// The document uses compact tables, including a single space in empty cells.
func tableRequirements(rule Rule) string {
	if detail := requirements(rule); detail != "" {
		return detail + " "
	}
	return ""
}

func requirements(rule Rule) string {
	var details []string
	for _, condition := range conditionRules {
		if rule.Has(condition.condition) {
			details = append(details, condition.description)
		}
	}
	if rule.Note != "" {
		details = append(details, rule.Note)
	}
	return strings.Join(details, " ")
}

// Levels generates deterministic tab-separated rows for before/after audits.
func Levels() string {
	var out strings.Builder
	for _, pattern := range HTTPPatterns() {
		rule := httpRoutes[pattern].Rule
		fmt.Fprintf(&out, "HTTP\t%s\t%s\t%s\n", pattern, rule.Level, requirements(rule))
	}
	for _, name := range MCPNames() {
		rule := mcpTools[name].Rule
		fmt.Fprintf(&out, "MCP\t%s\t%s\t%s\n", name, rule.Level, requirements(rule))
	}
	return out.String()
}
