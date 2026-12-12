package core

import (
	"strings"
	"testing"
)

func TestProjectGrantsDefinitionMatchesComments(t *testing.T) {
	withComment := func(comment string) string {
		return strings.Replace(projectManageGrantsTableV1, "TEXT NOT NULL", "TEXT"+comment+"NOT NULL", 1)
	}
	for _, tc := range []struct {
		name, definition string
		want             bool
	}{
		{"explicit binary grant identity", strings.Replace(projectManageGrantsTableV1, "TEXT NOT NULL REFERENCES", "TEXT NOT NULL COLLATE BINARY REFERENCES", 1), true},
		{"explicit quoted binary before null check", strings.Replace(projectManageGrantsTableV1, "TEXT NOT NULL", `TEXT COLLATE "binary" NOT NULL`, 1), true},
		{"wrong grant collation", strings.Replace(projectManageGrantsTableV1, "TEXT NOT NULL REFERENCES", "TEXT NOT NULL COLLATE NOCASE REFERENCES", 1), false},
		{"duplicate grant collation", strings.Replace(projectManageGrantsTableV1, "TEXT NOT NULL", "TEXT COLLATE BINARY NOT NULL COLLATE BINARY", 1), false},
		{"extra key collation", strings.Replace(projectManageGrantsTableV1, "credential_id,project_id))", "credential_id COLLATE BINARY,project_id))", 1), false},
		{"block separator", withComment("/* retained owner */"), true},
		{"line separator", withComment("-- retained owner\r\n"), true},
		{"unclosed block", projectManageGrantsTableV1 + " /* open", false},
		{"NUL in comment", withComment("/*\x00*/"), false},
		{"noncanonical constraint", strings.Replace(withComment("/* retained owner */"), "NOT NULL", "NULL", 1), false},
		{"quoted keyword", strings.Replace(withComment("/* retained owner */"), "NOT NULL", `"NOT" NULL`, 1), false},
		{"noncanonical literal", strings.Replace(withComment("/* retained owner */"), "IN(0,1)", "IN('0',1)", 1), false},
		{"byte limit", withComment("/*" + strings.Repeat(" ", maxCurrentDDLDecodedBytes) + "*/"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProjectGrantsDefinitionMatches(tc.definition); got != tc.want {
				t.Fatalf("definition match = %v, want %v", got, tc.want)
			}
		})
	}
}
