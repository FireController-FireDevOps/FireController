package mcpadapter

import (
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPermissionInventoryMatchesSDKDiscovery(t *testing.T) {
	ctx := t.Context()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	// Enable both connector selectors so the inventory includes the
	// connector-only discovery tool as well as all of the shared tools.
	server := connectorToolServer(profile.Binding{}, nil, true, true)
	session, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "permission-inventory"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	var discovered []string
	for params := (&mcp.ListToolsParams{}); ; {
		page, err := clientSession.ListTools(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range page.Tools {
			rule, ok := permissions.MCP(tool.Name)
			if !ok || rule.Level == "" || rule.ReadOnly != tool.Annotations.ReadOnlyHint {
				t.Fatalf("missing or invalid permission rule for %s", tool.Name)
			}
			discovered = append(discovered, tool.Name)
		}
		if page.NextCursor == "" {
			break
		}
		params.Cursor = page.NextCursor
	}
	slices.Sort(discovered)
	if want := permissions.MCPNames(); !slices.Equal(discovered, want) {
		t.Fatalf("SDK discovery and permission inventories differ: discovery=%v table=%v", discovered, want)
	}
}
