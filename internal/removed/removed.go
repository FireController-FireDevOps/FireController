// Package removed names features FireController no longer has, so a saved tool
// list, script or older client that still asks for one gets a plain answer.
package removed

import "strings"

// Code is the error code of every such answer.
const Code = "feature_removed"

// Feature is one removed feature and what to use now.
type Feature struct {
	name, instead string
	tools         []string // name prefixes
	commands      []string // starts of "command subcommand"
	paths         []string // below /api/v1/projects/{project_id}/
}

var features = []Feature{
	{
		name: "History collection", instead: "Nothing replaces it. Read a pull request's reviews on GitHub, or its reviews in FireController with review_runs.",
		tools: []string{"history_collection_"}, commands: []string{"history "}, paths: []string{"history/collections"},
	},
	{
		name: "Coordination import", instead: "Nothing replaces it. Create jobs with jobs_create and send messages with inbox_send.",
		tools: []string{"coordination_import_"}, commands: []string{"import "}, paths: []string{"coordination/imports"},
	},
	{
		name: "Project Map import", instead: "Nothing replaces it. Create or change map entries with map_entry_create and map_entry_replace.",
		tools: []string{"map_import_"}, commands: []string{"map import-"}, paths: []string{"map/import", "map/imports"},
	},
	{
		name: "Milestones and tracked items", instead: "Use jobs for work (jobs_create, jobs_list) and Project Map entries for goals and direction (map_entry_list).",
		tools: []string{"item_", "milestone_", "tracking_"}, commands: []string{"items ", "milestones "}, paths: []string{"tracking"},
	},
}

// Message says what happened, in one sentence.
func (f Feature) Message() string {
	return f.name + ": removed from FireController. Stored records are kept."
}

// Action says what to do instead.
func (f Feature) Action() string { return f.instead + " Do not retry this call." }

func find(match func(Feature) bool) (Feature, bool) {
	for _, f := range features {
		if match(f) {
			return f, true
		}
	}
	return Feature{}, false
}

// Tool finds the removed feature an MCP tool name belonged to.
func Tool(name string) (Feature, bool) {
	return find(func(f Feature) bool {
		for _, prefix := range f.tools {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	})
}

// Command finds the removed feature an fc command belonged to.
func Command(command, subcommand string) (Feature, bool) {
	line := command + " " + subcommand
	return find(func(f Feature) bool {
		for _, prefix := range f.commands {
			if strings.HasPrefix(line, prefix) {
				return true
			}
		}
		return false
	})
}

// Path finds the removed feature an API path belonged to.
func Path(path string) (Feature, bool) {
	rest, ok := strings.CutPrefix(path, "/api/v1/projects/")
	if !ok {
		return Feature{}, false
	}
	_, rest, _ = strings.Cut(rest, "/")
	return find(func(f Feature) bool {
		for _, base := range f.paths {
			if rest == base || strings.HasPrefix(rest, base+"/") {
				return true
			}
		}
		return false
	})
}
