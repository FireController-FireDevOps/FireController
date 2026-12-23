# Operator Variables

## Model

The retained history holds opaque operator-supplied strings and scope-specific
revisions. The daemon does not interpret arbitrary values as instructions.

## Backups

The matching backup reader recognizes retained `operator_variables` schema
and validates its history. Do not edit its tables. Use feature-specific
controls in [Operator settings](settings.md).
