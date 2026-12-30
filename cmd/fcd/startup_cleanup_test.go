package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestBusyNoticeCleanupDoesNotStopStartup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = ensureDaemonSchemas(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err = other.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if err = inbox.RetireTerminalPullNotices(t.Context(), store); err == nil {
		t.Fatal("fixture must refuse the cleanup's write")
	}
	if err = retireTerminalPullNotices(t.Context(), store); err != nil {
		t.Fatal("a refused cleanup stopped startup:", err)
	}
}
