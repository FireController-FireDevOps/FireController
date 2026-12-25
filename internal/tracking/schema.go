// Package tracking implements project-scoped milestones, work items and typed
// item links. It is generic: callers choose keys, labels and link targets, and
// FireController never reads repository files to populate it.
package tracking

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Domain is the schema domain recorded in the store and checked by backups.
const Domain = "project_tracking"

var currentSchema = []core.SchemaObject{
	{Type: "table", Name: "tracking_milestones", Table: "tracking_milestones", SQL: `CREATE TABLE tracking_milestones (project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,key TEXT NOT NULL,state TEXT NOT NULL CHECK(state IN ('open','closed')),revision INTEGER NOT NULL CHECK(revision>=1),record_json TEXT NOT NULL,PRIMARY KEY(project_id,key))`},
	{Type: "table", Name: "tracking_milestone_history", Table: "tracking_milestone_history", SQL: `CREATE TABLE tracking_milestone_history (project_id TEXT NOT NULL,milestone_key TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),actor_id TEXT NOT NULL,record_json TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(project_id,milestone_key,revision),FOREIGN KEY(project_id,milestone_key) REFERENCES tracking_milestones(project_id,key) ON DELETE CASCADE)`},
	{Type: "table", Name: "tracking_items", Table: "tracking_items", SQL: `CREATE TABLE tracking_items (project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,key TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN ('planned','active','blocked','deferred','done','dropped')),milestone_key TEXT,parent_key TEXT,position INTEGER NOT NULL CHECK(position>=0),revision INTEGER NOT NULL CHECK(revision>=1),record_json TEXT NOT NULL,PRIMARY KEY(project_id,key),FOREIGN KEY(project_id,milestone_key) REFERENCES tracking_milestones(project_id,key),FOREIGN KEY(project_id,parent_key) REFERENCES tracking_items(project_id,key))`},
	{Type: "index", Name: "tracking_items_order", Table: "tracking_items", SQL: `CREATE INDEX tracking_items_order ON tracking_items(project_id,position,key)`},
	{Type: "index", Name: "tracking_items_milestone", Table: "tracking_items", SQL: `CREATE INDEX tracking_items_milestone ON tracking_items(project_id,milestone_key,status)`},
	{Type: "index", Name: "tracking_items_parent", Table: "tracking_items", SQL: `CREATE INDEX tracking_items_parent ON tracking_items(project_id,parent_key,status)`},
	{Type: "table", Name: "tracking_item_history", Table: "tracking_item_history", SQL: `CREATE TABLE tracking_item_history (project_id TEXT NOT NULL,item_key TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),actor_id TEXT NOT NULL,record_json TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(project_id,item_key,revision),FOREIGN KEY(project_id,item_key) REFERENCES tracking_items(project_id,key) ON DELETE CASCADE)`},
	{Type: "table", Name: "tracking_item_links", Table: "tracking_item_links", SQL: `CREATE TABLE tracking_item_links (project_id TEXT NOT NULL,item_key TEXT NOT NULL,target_type TEXT NOT NULL CHECK(target_type IN ('job','pr','route','note','item','url')),target_ref TEXT NOT NULL,role TEXT NOT NULL CHECK(role IN ('delivers','proof','blocks','related')),PRIMARY KEY(project_id,item_key,target_type,target_ref,role),FOREIGN KEY(project_id,item_key) REFERENCES tracking_items(project_id,key) ON DELETE CASCADE)`},
	{Type: "index", Name: "tracking_item_links_target", Table: "tracking_item_links", SQL: `CREATE INDEX tracking_item_links_target ON tracking_item_links(project_id,target_type,target_ref,item_key)`},
}

// SchemaSQL returns an owned copy of this domain's canonical physical schema.
func SchemaSQL() []string {
	statements := make([]string, 0, len(currentSchema))
	for _, object := range currentSchema {
		statements = append(statements, object.SQL)
	}
	return statements
}

// TableNames lists the tables SchemaSQL creates, in creation order.
func TableNames() []string {
	return []string{"tracking_milestones", "tracking_milestone_history", "tracking_items", "tracking_item_history", "tracking_item_links"}
}

// EnsureSchema runs during exclusive startup, after the core project schema.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, Domain, 1, currentSchema, matchSchemaDDL, nil)
}

func matchSchemaDDL(actual, expected string) bool {
	return actual == expected
}
