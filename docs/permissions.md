# Mounted route and tool inventory

The [local API](local-api.md) and [MCP guide](mcp.md) define authorization and operation-specific guards. Discovery is not permission to act.

Two local diagnostic tests list the current mounted metadata without connecting to a provider, loading an operator credential or opening a service listener:

```sh
go test -v -run '^TestMountedRouteInventory$' ./cmd/fcd
go test -v -run '^TestMountedSDKToolInventory$' ./internal/mcpadapter
```

The first lists the actual route registration pattern and its discovery class, including private mounted routes that never appear in the authenticated route index. It inspects a locally composed daemon with a disposable fixture store and its selected configuration. The second walks the official SDK's discovery pages for bound and connector tool configurations, reporting the annotations of the tools actually registered. An annotation describes the tool, not the caller's authority. The fixture does not call the tools.

These inventories do not grant permissions, expose private registrations through HTTP, assert that every optional live capability is configured, or replace the current handler and transaction authorization checks. A missing or changed registration is a prompt to inspect the owning contract and its tests.
