package core

import "testing"

// A browser session never changes site-wide settings, not even in the
// operations home project with an administrator's sign-in.
func TestSiteSettingsRefuseBrowserSessions(t *testing.T) {
	s, _ := multiConnectorFixture(t, 1)
	if _, err := s.db.Exec(`INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,'project-00','test','2026-12-23T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{false, true} {
		if err := checkSiteSettings(t.Context(), s.db, Scope{ProjectID: "project-00"}, admin); err != nil {
			t.Fatal(admin, err)
		}
		if err := checkSiteSettings(t.Context(), s.db, Scope{ProjectID: "project-00", sessionProject: "project-00", sessionManage: true}, admin); err == nil {
			t.Fatal("a browser session was allowed", admin)
		}
	}
}
