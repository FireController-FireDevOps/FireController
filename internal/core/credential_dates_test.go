package core

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCredentialDatesUpgradeAndUndo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	open := func() *Store {
		s, err := Open(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	undo, err := os.ReadFile("testdata/undo_credential_dates.sql")
	if err != nil {
		t.Fatal(err)
	}
	s := open()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO credentials VALUES('old','one',?,0,0)", tokenHash("old"))
	exec(string(undo))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	exec("INSERT INTO credentials VALUES('new','two',?,0,0)", tokenHash("new"))
	var created, used string
	if err := s.DB().QueryRow("SELECT created_at,last_used_at FROM credential_dates WHERE credential_id='new'").Scan(&created, &used); err != nil || used != "" {
		t.Fatal(err, used)
	}
	if _, err := time.Parse(time.RFC3339Nano, created); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if !s.saveCredentialUse(t.Context(), credentialUse{"old", now}) {
		t.Fatal("first use")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if s.saveCredentialUse(t.Context(), credentialUse{"old", now.Add(59 * time.Minute)}) {
		t.Fatal("wrote twice in an hour")
	}
	if !s.saveCredentialUse(t.Context(), credentialUse{"old", now.Add(time.Hour)}) {
		t.Fatal("missed next hour")
	}
	if err := s.DB().QueryRow("SELECT created_at,last_used_at FROM credential_dates WHERE credential_id='old'").Scan(&created, &used); err != nil || created != "" || used != ReceiptTimestamp(now.Add(time.Hour)) {
		t.Fatal(err, created, used)
	}
	exec(string(undo))
	var count int
	if err := s.DB().QueryRow("SELECT count(*) FROM credentials WHERE id IN ('old','new')").Scan(&count); err != nil || count != 2 {
		t.Fatal("lost credential", err)
	}
}

func TestCredentialUseDoesNotBlockAuthentication(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "private"), WithCredentialTracking())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.DB().Exec("INSERT INTO credentials VALUES('login','person',?,0,0)", tokenHash("example")); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer example")
	if _, err := s.Authenticate(r); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var used string
		if err := s.DB().QueryRow("SELECT last_used_at FROM credential_dates WHERE credential_id='login'").Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("use not recorded")
		}
		time.Sleep(time.Millisecond * 10)
	}
	s.stopCredentials()
	<-s.credentialDone
	for i := 0; i <= cap(s.credentialUses); i++ {
		if _, err := s.Authenticate(r); err != nil {
			t.Fatal(err)
		}
	}
}
