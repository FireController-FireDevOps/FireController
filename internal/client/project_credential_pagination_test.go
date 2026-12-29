package client

import (
	"fmt"
	"testing"
)

func TestProjectCredentialPageRejectsInvalidContinuation(t *testing.T) {
	page := ProjectCredentialList{Items: make([]ProjectCredential, 200), Cursor: "next", HasMore: true}
	for i := range page.Items {
		page.Items[i] = ProjectCredential{ID: fmt.Sprintf("credential_%03d", i), Kind: "personal", OtherProjects: []string{"one", "two"}}
	}
	if !validProjectCredentialPage(page, "incoming") || validProjectCredentialPage(page, "next") {
		t.Fatal("expected a new cursor on a full page")
	}
	page.Items[1] = page.Items[0]
	if validProjectCredentialPage(page, "incoming") {
		t.Fatal("duplicate credential accepted")
	}
	page.Items = page.Items[:1]
	if validProjectCredentialPage(page, "incoming") {
		t.Fatal("short page with continuation accepted")
	}
	page.Cursor = ""
	page.HasMore = false
	if !validProjectCredentialPage(page, "incoming") {
		t.Fatal("short final page rejected")
	}
	page.Items[0].OtherProjects = []string{"one", "one"}
	if validProjectCredentialPage(page, "incoming") {
		t.Fatal("duplicate shared project accepted")
	}
}
