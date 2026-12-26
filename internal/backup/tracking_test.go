package backup

import "testing"

// seedTrackingRestore stores the rows the removed milestones and tracked items
// wrote. Their tables are kept, so a backup must still carry them unchanged.
func seedTrackingRestore(t *testing.T, f *restoreFixture) {
	t.Helper()
	const at = "2026-10-20T01:02:03Z"
	for _, insert := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tracking_milestones(project_id,key,state,revision,record_json) VALUES(?,'v1','open',1,'{"title":"First release"}')`, []any{f.project}},
		{`INSERT INTO tracking_milestone_history(project_id,milestone_key,revision,actor_id,record_json,created_at) VALUES(?,'v1',1,?,'{"title":"First release"}',?)`, []any{f.project, f.principal, at}},
		{`INSERT INTO tracking_items(project_id,key,status,milestone_key,parent_key,position,revision,record_json) VALUES(?,'P','planned','v1',NULL,0,1,'{"title":"Parent"}')`, []any{f.project}},
		{`INSERT INTO tracking_items(project_id,key,status,milestone_key,parent_key,position,revision,record_json) VALUES(?,'P.1','done','v1','P',0,2,'{"title":"Child"}')`, []any{f.project}},
		{`INSERT INTO tracking_item_history(project_id,item_key,revision,actor_id,record_json,created_at) VALUES(?1,'P',1,?2,'{"title":"Parent"}',?3),(?1,'P.1',1,?2,'{"title":"Child"}',?3),(?1,'P.1',2,?2,'{"title":"Child"}',?3)`, []any{f.project, f.principal, at}},
		{`INSERT INTO tracking_item_links(project_id,item_key,target_type,target_ref,role) VALUES(?1,'P.1','pr','example/project#12','delivers'),(?1,'P.1','item','P','related')`, []any{f.project}},
	} {
		if _, err := f.store.DB().ExecContext(t.Context(), insert.query, insert.args...); err != nil {
			t.Fatal(insert.query, err)
		}
	}
}
