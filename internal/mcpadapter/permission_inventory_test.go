package mcpadapter

import (
	"maps"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Inspect the mounted SDK metadata without calling a tool, loading a profile
// or opening a service connection. An annotation is not a grant.
func TestMountedSDKToolInventory(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "bound"
		var connector *remoteMCP
		if remote {
			name = "connector"
			connector = &remoteMCP{}
		}
		t.Run(name, func(t *testing.T) {
			st, ct := mcp.NewInMemoryTransports()
			server := connectorToolServer(profile.Binding{}, connector, remote, remote)
			ss, err := server.Connect(t.Context(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "inventory-fixture"}, nil)
			cs, err := client.Connect(t.Context(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			type annotation struct{ readOnly, idempotent, destructive, openWorld bool }
			seen := map[string]annotation{}
			cursor := ""
			cursors := map[string]bool{}
			for {
				page, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				for _, tool := range page.Tools {
					if _, ok := seen[tool.Name]; ok || tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || tool.Annotations.OpenWorldHint == nil {
						t.Fatal("invalid mounted tool metadata", tool.Name)
					}
					a := tool.Annotations
					seen[tool.Name] = annotation{a.ReadOnlyHint, a.IdempotentHint, *a.DestructiveHint, *a.OpenWorldHint}
				}
				if page.NextCursor == "" {
					break
				}
				if cursors[page.NextCursor] {
					t.Fatal("discovery cursor repeated")
				}
				cursors[page.NextCursor] = true
				cursor = page.NextCursor
			}
			for name, readOnly := range map[string]bool{"inbox_snapshot": true, "inbox_events": true, "wait_for_messages": true, "job_update": false, "inbox_send": false} {
				a, ok := seen[name]
				if !ok || a.readOnly != readOnly {
					t.Fatalf("mounted tool %s: %+v", name, a)
				}
			}
			_, connectorProjects := seen[connectorProjectsTool]
			if connectorProjects != remote {
				t.Fatal("connector-only discovery changed")
			}
			// Mounting already refuses a tool the table lacks or contradicts.
			// The connector discovers every row; a bound worker, all but one.
			want := permissions.MCPNames()
			if !remote {
				want = slices.DeleteFunc(want, func(name string) bool { return name == connectorProjectsTool })
			}
			if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, want) {
				t.Fatalf("mounted tools and the permission table differ:\nmounted %v\ntable   %v", got, want)
			}
			names := make([]string, 0, len(seen))
			for name := range seen {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				a := seen[name]
				t.Logf("%s\tread_only=%t idempotent=%t destructive=%t open_world=%t", name, a.readOnly, a.idempotent, a.destructive, a.openWorld)
			}
		})
	}
}
