package removed

import "testing"

func TestRemovedFeaturesAreFoundByEveryOldName(t *testing.T) {
	for _, name := range []string{"history_collection_read", "coordination_import_apply", "map_import_history", "item_list", "milestone_read", "tracking_batch"} {
		if f, ok := Tool(name); !ok || f.Message() == "" || f.Action() == "" {
			t.Error("tool not answered", name)
		}
	}
	for _, c := range [][2]string{{"history", "collect"}, {"history", ""}, {"import", "preview"}, {"map", "import-apply"}, {"items", "list"}, {"milestones", ""}} {
		if _, ok := Command(c[0], c[1]); !ok {
			t.Error("command not answered", c)
		}
	}
	for _, path := range []string{"history/collections", "history/collections/one/pages", "coordination/imports", "coordination/imports/apply", "map/import/preview", "map/imports/a/history/1", "tracking/items", "tracking/batch"} {
		if _, ok := Path("/api/v1/projects/p/" + path); !ok {
			t.Error("path not answered", path)
		}
	}
	for _, name := range []string{"job_history", "review_runs", "review_import_apply", "map_entry_list"} {
		if _, ok := Tool(name); ok {
			t.Error("live tool called removed", name)
		}
	}
	for _, c := range [][2]string{{"jobs", "history"}, {"map", "list"}, {"reviews", "import-preview"}} {
		if _, ok := Command(c[0], c[1]); ok {
			t.Error("live command called removed", c)
		}
	}
	for _, path := range []string{"/api/v1/projects/p/map/entries", "/history/collections", "/api/v1/projects/p/history/collectionsx"} {
		if _, ok := Path(path); ok {
			t.Error("live path called removed", path)
		}
	}
}
