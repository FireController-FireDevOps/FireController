package permissions

import (
	"os"
	"testing"
)

func TestGeneratedReference(t *testing.T) {
	doc, err := os.ReadFile("../../docs/permissions.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(doc) != Reference() {
		t.Fatal("permission reference is stale; run go generate ./internal/permissions")
	}
}
