# Which settings can an operator change?

This reference separates supported configuration surfaces from unavailable donor design. See [operator settings](../../settings.md) for the current release boundary.

## Invariants

- Use the current feature-specific record and its authorization, revision and idempotency checks.
- Retained configuration and historical evidence do not grant a new permission or prove that a corresponding mutation is supported.
- Review requirements, execution configuration, scheduling and the authority to start a provider operation are separate concerns; a configuration change grants no review credit or merge authority.

## Reference inventory counts

The earlier inventory measured a different feature set. Its registry counts are not a count of the controls available in this checkout. The sections below distinguish operator-facing records, host configuration and fixed behavior.

## Settings registry

A generic typed settings registry and its client, HTTP and browser write surfaces are not included. Use the current [operator settings](../../settings.md) guide rather than a generic settings operation.

## Per-PR, worker and role records

Use [review execution](../../review-execution.md) for the configured capability and queue, [review round controls](../../review-round-controls.md) for per-PR budgets, [project presentation](../../project-presentation.md) for presentation, [worker pause](../../worker-pause.md) and [worker wake](../../worker-wake.md) for worker records. This checkout has no dedicated per-PR scheduling pause, queue-priority edit, follow/mute preference mutation or role-management control. Retained metadata is not authorization to change it.

## Startup and host

Host-owned executables, credentials, storage and deployment parameters are not project write settings. Use the matching [hosting](../../hosting.md), [backups](../../backups.md), [review execution configuration](../../review-execution.md#operator-capabilities-and-project-configuration) and [instance health](../../instance-health.md) contracts for supported startup controls. Do not infer an installed deployment helper from this inventory.

## Fixed in code

The current service owns bounded retries, scheduling passes, source acquisition and health checks. Their behavior is described in [review scheduling](../../review-scheduling.md), [source retry design](../../source-preparation-retry-design.md), [review execution](../../review-execution.md) and [instance health](../../instance-health.md). Fixed bounds and internal constants are not operator-editable settings.
