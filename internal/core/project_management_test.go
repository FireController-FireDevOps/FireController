package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectManagementScopeCannotEscapeOrSurviveDowngrade(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO projects VALUES('one','One',1,'owner/one'),('two','Two',2,'owner/two')`,
		`INSERT INTO credentials VALUES('manager','principal-manager','` + tokenHash("synthetic-project-manager") + `',0,0)`,
		`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('manager','one',1,1,1),('manager','two',1,1,0)`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest("POST", "/owned-operation", nil)
	r.SetPathValue("project_id", "one")
	r.Header.Set("Authorization", "Bearer synthetic-project-manager")
	managed, err := s.AdminScope(r)
	if err != nil || !managed.Administrative() {
		t.Fatalf("own management scope: %v", err)
	}
	ordinary, err := s.Scope(r, "write")
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"two", ""} {
		r.SetPathValue("project_id", project)
		if _, err := s.AdminScope(r); err == nil {
			t.Fatal("manager gained another project's or instance administration")
		}
	}
	mutation := Mutation{Operation: "test.project.manage", Target: "settings", Key: "original-key", Request: struct{}{}}
	_, err = s.Mutate(ctx, managed, mutation, func(context.Context, *sql.Tx) (any, error) { return map[string]string{"outcome": "saved"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE grants SET can_manage=0 WHERE credential_id='manager' AND project_id='one'`); err != nil {
		t.Fatal(err)
	}
	called := false
	err = s.Read(ctx, managed, func(context.Context, *sql.Tx) error { called = true; return nil })
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "forbidden" || called {
		t.Fatal("management read survived downgrade", err)
	}
	if _, _, err := s.Replay(ctx, managed, mutation); !errors.As(err, &failure) || failure.Code != "forbidden" {
		t.Fatal("management receipt leaked after downgrade", err)
	}
	if _, err := s.Mutate(ctx, managed, mutation, func(context.Context, *sql.Tx) (any, error) { called = true; return nil, nil }); !errors.As(err, &failure) || failure.Code != "forbidden" || called {
		t.Fatal("management mutation survived downgrade", err)
	}
	if err := s.Read(ctx, ordinary, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatal("ordinary read/write grant changed", err)
	}
	copy := ordinary
	copy.ProjectID = "two"
	copy.admin = true
	if err := s.Read(ctx, copy, func(context.Context, *sql.Tx) error { return nil }); !errors.As(err, &failure) || failure.Code != "forbidden" {
		t.Fatal("copied project scope escaped management boundary", err)
	}
}

func TestProjectManagementStartupPreservesExistingGrantsWithoutElevation(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "private")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects VALUES('one','One',1,'owner/one'); INSERT INTO project_handles VALUES('one','one')`,
		`INSERT INTO credentials VALUES('writer','principal-writer','` + tokenHash("synthetic-writer") + `',0,0)`,
		`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('writer','one',1,1)`,
	} {
		if _, err = s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var read, write, manage int
	if err = s.DB().QueryRow(`SELECT can_read,can_write,can_manage FROM grants WHERE credential_id='writer'`).Scan(&read, &write, &manage); err != nil || read != 1 || write != 1 || manage != 0 {
		t.Fatal("existing writer changed or elevated", err)
	}
	if _, err = s.DB().Exec(`UPDATE grants SET can_read=0,can_manage=1 WHERE credential_id='writer'`); err == nil {
		t.Fatal("management without read/write was stored")
	}
}

const ordinaryUTF16ProjectID = "opaque/雪 🔥"

func TestProjectHandleUTF16StartupKeepsAssignedCanonicalHandle(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "firecontroller.sqlite")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			// SQLite persists its encoding only after the first schema write.
			if _, err := db.ExecContext(ctx, "PRAGMA encoding='"+encoding+"'; PRAGMA auto_vacuum=INCREMENTAL; CREATE TABLE fixture_encoding(x); DROP TABLE fixture_encoding"); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			handle := strings.Repeat("h", maxProjectHandleBytes)
			if err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Legacy',1,'owner/legacy')`, ordinaryUTF16ProjectID); err != nil {
					return err
				}
				_, err := AssignProjectHandle(ctx, tx, ordinaryUTF16ProjectID, "Legacy", handle)
				return err
			}); err != nil {
				s.Close()
				t.Fatal(err)
			}
			var actualBytes int
			if err := s.DB().QueryRowContext(ctx, `SELECT length(CAST(handle AS BLOB)) FROM project_handles`).Scan(&actualBytes); err != nil || actualBytes != 2*maxProjectHandleBytes {
				s.Close()
				t.Fatalf("fixture does not retain the handle in UTF-16: bytes=%d, err=%v", actualBytes, err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(ctx, dir)
			if err != nil {
				t.Fatal("startup refused the assigned handle", err)
			}
			defer s.Close()
			if got, err := s.ProjectHandle(ctx, ordinaryUTF16ProjectID); err != nil || got != handle {
				t.Fatalf("startup changed the handle: %q, %v", got, err)
			}
		})
	}
}

func TestStoredProjectIDsRefuseMalformedUTF16(t *testing.T) {
	for _, codec := range []struct{ name, high, low string }{
		{"UTF-16le", "00d86100", "00dc"}, {"UTF-16be", "d8000061", "dc00"},
	} {
		t.Run(codec.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "private.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, "PRAGMA encoding='"+codec.name+"'; CREATE TABLE projects(id TEXT PRIMARY KEY)"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO projects VALUES(?)", ordinaryUTF16ProjectID); err != nil {
				t.Fatal(err)
			}
			if ok, err := StoredProjectIDsValid(ctx, db); err != nil || !ok {
				t.Fatal("valid opaque Unicode refused", ok, err)
			}
			for _, bad := range []string{codec.high, codec.low} {
				if _, err := db.ExecContext(ctx, "INSERT INTO projects VALUES(CAST(x'"+bad+"' AS TEXT))"); err != nil {
					t.Fatal(err)
				}
				if ok, err := StoredProjectIDsValid(ctx, db); err != nil || ok {
					t.Fatal("malformed UTF-16 accepted", ok, err)
				}
				if _, err := db.ExecContext(ctx, "DELETE FROM projects WHERE CAST(id AS BLOB)=x'"+bad+"'"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDeleteProjectRowsMatchesWholeForeignKeys(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Two different attempts can release identical capture bytes.
	for _, q := range []string{
		`INSERT INTO projects VALUES('one','One',1,'owner/one'),('two','Two',2,'owner/two')`,
		`INSERT INTO review_execution_config SELECT id,1,'{}' FROM projects`,
		`INSERT INTO review_operations(id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at)
		 SELECT 'op-'||id,id,'actor','worker',1,1,'hosted','head','completed',1,'','attempt-'||id,'now','now' FROM projects`,
		`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
		 SELECT attempt_id,id,project_id,'hosted','account','done',1,'{}','','' FROM review_operations`,
		`INSERT INTO review_hosted_observations SELECT 'obs-'||id,project_id,id,operation_id,1,'shared',1,'{}' FROM review_execution_attempts`,
		`INSERT INTO review_hosted_capture_releases SELECT attempt_id,capture_sha256,'now' FROM review_hosted_observations`,
		// Exercise schema discovery on a new table with two independent keys to the same parent.
		`CREATE TABLE extra_links (src TEXT, src_rev INTEGER, dst TEXT, dst_rev INTEGER,
		 FOREIGN KEY(src,src_rev) REFERENCES review_execution_config(project_id,revision),
		 FOREIGN KEY(dst,dst_rev) REFERENCES review_execution_config(project_id,revision))`,
		`INSERT INTO extra_links VALUES ('one',1,'two',1),('two',1,'one',1),('two',1,'two',1)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const triggers = `SELECT group_concat(name||sql) FROM (SELECT name,sql FROM sqlite_schema WHERE type='trigger' ORDER BY name)`
	var before, after string
	if err := tx.QueryRowContext(ctx, triggers).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteProjectRows(ctx, tx, "one", ""); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, triggers).Scan(&after); err != nil || after != before {
		t.Fatal("triggers changed", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*)=1 AND min(id)='two' FROM projects`,
		// Its delete triggers mark a completed review's proof again once that is gone.
		`SELECT count(*)=1 AND min(project_id)='two' FROM review_comparison_proofs`,
		`SELECT count(*)=1 AND min(attempt_id)='attempt-two' FROM review_hosted_capture_releases`,
		`SELECT count(*)=1 AND min(src)='two' AND min(dst)='two' FROM extra_links`,
	} {
		var ok bool
		if err := s.DB().QueryRowContext(ctx, q).Scan(&ok); err != nil || !ok {
			t.Errorf("wrong survivors for %s: ok=%t err=%v", q, ok, err)
		}
	}
}
