package client

import (
	"fmt"
	"strings"
	"testing"
)

func TestProjectCredentialPageRejectsInvalidContinuation(t *testing.T) {
	shared := make([]string, 32)
	for i := range shared {
		shared[i] = fmt.Sprintf("p%02d", i)
	}
	row := ProjectCredential{ID: "credential_first", Kind: "personal", OtherProjects: shared, OtherProjectsCursor: "other-next"}
	page := ProjectCredentialList{Items: []ProjectCredential{row}, Cursor: "page-next"}
	if validProjectCredentialPage(page, "", "incoming") {
		t.Fatal("short primary page with continuation accepted")
	}
	for i := 1; i < 32; i++ {
		page.Items = append(page.Items, ProjectCredential{ID: fmt.Sprintf("credential_next_%02d", i), Kind: "personal"})
	}
	if !validProjectCredentialPage(page, "", "incoming") {
		t.Fatal("valid primary continuation rejected")
	}
	if validProjectCredentialPage(page, "", "page-next") {
		t.Fatal("nonadvancing credential cursor accepted")
	}
	if validProjectCredentialPage(ProjectCredentialList{Items: []ProjectCredential{row, row}}, "", "") {
		t.Fatal("duplicate credential ID accepted")
	}
	page.Cursor = ""
	page.Items = page.Items[:1]
	if !validProjectCredentialPage(page, "", "incoming") {
		t.Fatal("short final page rejected")
	}
	if !validProjectCredentialPage(page, row.ID, "other-previous") {
		t.Fatal("valid shared-project continuation rejected")
	}
	if validProjectCredentialPage(page, "credential_different", "other-previous") ||
		validProjectCredentialPage(page, row.ID, "other-next") {
		t.Fatal("wrong-credential or nonadvancing shared-project cursor accepted")
	}
	page.Items[0].OtherProjects = []string{strings.Repeat("x", 63), strings.Repeat("x", 63)}
	page.Items[0].OtherProjectsCursor = ""
	if validProjectCredentialPage(page, row.ID, "other-previous") {
		t.Fatal("duplicate shared project handle accepted")
	}
}
