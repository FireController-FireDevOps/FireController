# Operator settings

This checkout has no generic typed-settings HTTP registry, generic settings CLI command, MCP settings tools, or matching generic Settings-page control. Dispatch holds and automatic branch restacking are not exposed. Use the feature-specific controls documented below; these controls are not substitutes for an unavailable dispatch hold.

## Settings kept in their own record

Review requirements, incoming-finding policy and new-PR sizing use `review_policy_read` and `review_policy_configure`; see [review controls](review-controls.md). Execution configuration uses `review_execution_read` and `review_execution_configure`; see [review execution](review-execution.md). Health configuration uses the existing [Health settings](instance-health.md#api-and-clients). Read the current record and use its documented revision and authorization guard before changing it.

The [operator configuration reference](design/operations/settings.md) explains the distinction between project records and host-owned configuration. Per-PR rounds, worker pauses and wake enrollment have their own supported controls; see [round controls](review-round-controls.md), [worker pause](worker-pause.md) and [worker wake](worker-wake.md).

## Access and tools

Use only the feature-specific commands and registered MCP tools advertised by the matching client and connected instance. The owning contract defines the required access, exact request and idempotency behavior. The generic Settings page and generic settings mutation routes are not provided in this checkout.

## Storage and restore

Retained records do not establish the availability of a write control. Backup and inactive restore follow the [backup contract](backups.md) and matching-version recovery rules. Do not assume a generic registry, inherited override or dispatch-hold state can be written here.
