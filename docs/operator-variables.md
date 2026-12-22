# Operator Variables

The generic operator-variable interfaces are not exposed in this checkout:
the daemon does not register `/vars`, the matching CLI has no `vars` command
group, and the MCP adapter exposes no `var_read`.

Retained storage and backup validation do not establish API availability.
The full [historical donor contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/operator-variables.md)
retains the original model, scope, access and client details.

## Model

The retained history holds opaque operator-supplied strings and scope-specific
revisions. The daemon does not interpret arbitrary values as instructions.

## Access

There is no registered generic variable read or write surface in this
checkout. Historical permission rules do not grant access to such a surface.

## API

The generic variable routes are not registered. Do not use historical route
examples as current operational commands.

## Clients

No generic variable CLI or MCP tools are exposed. Use the feature-specific
controls in [Operator settings](settings.md) where the current checkout
documents and supports them.

## Backups

The matching backup reader recognizes retained `operator_variables` schema
and validates its history. That is retained-data compatibility, not
qualification of a variable API or an instruction to edit its tables.
