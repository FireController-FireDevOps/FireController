package core

import (
	"database/sql"
	"testing"
)

func TestNewUserNameTakesFirstGapWithUnicodeFolding(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(usersTableSQL); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Uſer 1", "USER 2", "User 03", "User 4", "A User 3"} {
		if _, err := tx.Exec(`INSERT INTO users VALUES(?,?,'','')`, name, name); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := newUserName(t.Context(), tx); err != nil || got != "User 3" {
		t.Fatalf("first free name %q, %v", got, err)
	}
}
