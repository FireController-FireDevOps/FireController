package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnreadableWakeCursorsPreserveTheOriginal(t *testing.T) {
	for _, data := range []string{"null", "{", `{"host":1}`} {
		path := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		store := openCursorStore(path)
		if _, err := openHostWakeLedger(store, "host"); err == nil {
			t.Fatal("opened damaged ledger")
		}
		if err := store.replace("other", "new"); err == nil {
			t.Fatal("replaced damaged state")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != data {
			t.Fatalf("original changed: %q, %v", got, err)
		}
	}
}
