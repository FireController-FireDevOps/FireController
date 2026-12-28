package backup

import (
	"encoding/json"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/tracking"
)

func trackingRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := newRestoreFixture(t)
	seedTrackingRestore(t, f)
	return f
}

func seedTrackingRestore(t *testing.T, f *restoreFixture) {
	t.Helper()
	if err := tracking.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	seedRetainedMilestone(t, f, "v1", "First release", "", 0)
	at := "2025-03-01T00:00:00.000000000Z"
	later := "2025-03-02T00:00:00.000000000Z"
	parent := tracking.Item{Key: "P", ProjectID: f.project, Revision: 1, Title: "Parent", Status: "planned", Milestone: "v1", Labels: []string{}, Links: []tracking.Link{}, CreatedAt: at, UpdatedAt: at}
	child := tracking.Item{Key: "P.1", ProjectID: f.project, Revision: 1, Title: "Child", Status: "planned", Milestone: "v1", Parent: "P", Labels: []string{}, Links: []tracking.Link{}, CreatedAt: at, UpdatedAt: at}
	seedRetainedItem(t, f, parent, true)
	seedRetainedItem(t, f, child, true)
	child.Revision = 2
	child.UpdatedAt = later
	child.Links = []tracking.Link{{Type: "item", Ref: "P", Role: "related"}, {Type: "pr", Ref: "synthetic/restore#12", Role: "delivers"}}
	seedRetainedItem(t, f, child, false)
	child.Revision = 3
	child.UpdatedAt = "2025-03-03T00:00:00.000000000Z"
	child.Status = "done"
	seedRetainedItem(t, f, child, false)

}

func TestTrackingBundleRejectsInconsistentRetainedState(t *testing.T) {
	f := trackingRestoreFixture(t)
	copyBundle := historyInventoryBundleCopies(restoreBundle(t, f))
	for _, change := range []string{
		`DELETE FROM tracking_item_history WHERE revision=1`,
		`DELETE FROM tracking_item_links WHERE target_type='pr'`,
		`DROP INDEX tracking_items_parent`,
	} {
		t.Run(change, func(t *testing.T) {
			bundle := copyBundle(t)
			mutateBundleSQL(t, bundle.Path, change)
			_, err := Inspect(t.Context(), bundle.Path)
			backupCode(t, err, "backup_invalid")
		})
	}
}

func seedRetainedMilestone(t *testing.T, f *restoreFixture, key, title, description string, position int64) {
	t.Helper()
	at := "2025-03-01T00:00:00.000000000Z"
	m := tracking.Milestone{Key: key, ProjectID: f.project, Revision: 1, Title: title, Description: description, State: "open", Position: position, CreatedAt: at, UpdatedAt: at}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("INSERT INTO tracking_milestones(project_id,key,state,revision,record_json) VALUES(?,?,?,?,?)", f.project, key, m.State, m.Revision, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("INSERT INTO tracking_milestone_history(project_id,milestone_key,revision,actor_id,record_json,created_at) VALUES(?,?,?,?,?,?)", f.project, key, m.Revision, f.principal, string(raw), at); err != nil {
		t.Fatal(err)
	}
}

func seedRetainedItem(t *testing.T, f *restoreFixture, i tracking.Item, create bool) {
	t.Helper()
	raw, err := json.Marshal(i)
	if err != nil {
		t.Fatal(err)
	}
	var parent any
	if i.Parent != "" {
		parent = i.Parent
	}
	if create {
		_, err = f.store.DB().Exec("INSERT INTO tracking_items(project_id,key,status,milestone_key,parent_key,position,revision,record_json) VALUES(?,?,?,?,?,?,?,?)", i.ProjectID, i.Key, i.Status, i.Milestone, parent, i.Position, i.Revision, string(raw))
	} else {
		_, err = f.store.DB().Exec("UPDATE tracking_items SET status=?,revision=?,record_json=? WHERE project_id=? AND key=?", i.Status, i.Revision, string(raw), i.ProjectID, i.Key)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("INSERT INTO tracking_item_history(project_id,item_key,revision,actor_id,record_json,created_at) VALUES(?,?,?,?,?,?)", i.ProjectID, i.Key, i.Revision, f.principal, string(raw), i.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("DELETE FROM tracking_item_links WHERE project_id=? AND item_key=?", i.ProjectID, i.Key); err != nil {
		t.Fatal(err)
	}
	for _, l := range i.Links {
		if _, err = f.store.DB().Exec("INSERT INTO tracking_item_links(project_id,item_key,target_type,target_ref,role) VALUES(?,?,?,?,?)", i.ProjectID, i.Key, l.Type, l.Ref, l.Role); err != nil {
			t.Fatal(err)
		}
	}
}
