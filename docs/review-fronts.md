# Stored Review Fronts

## Implementation status

Native selection retains bounded source observations for its internal admission and retry logic. This checkout does not register a dedicated fronts read or expose its browser presentation. Do not infer a current front from the first open merge head or retained review counts; use [current lane diagnostics](review-scheduling.md#cli-and-mcp) and [retained operation status](review-operations.md#discovery-and-compact-status).

## Purpose and authority

Hosted and CLI source assessment are separate. The native queue-selection evaluator owns current ordering and holds; an observation or a stored queue position does not reserve capacity, authorize dispatch, establish CI readiness or permit a merge. Actual requests acquire fresh source facts for live candidates and their comparison dependencies under the ordinary admission path. See [review execution](review-execution.md) and the [review routing contract](review-routes.md#source-and-receiving-authority).

## Bounded source cache

The native selector retains at most one source frame per project and channel, bound to the repository and configuration revision. The frame records a check time, an ordered prefix, completeness and any source refusal. Each entry retains source comparison identity, state, head/base/ref, effective parent, changed-file count, source observation time and whether the entry was visible in the stored workspace. Titles, captures, credentials and historical bodies are not part of the frame.

The retained canonical prefix is capped at 128 KiB. An Auto-derived selection order can be retained with its prefix only when it is a complete permutation of the configured queue and differs from the stored order. Validation requires every retained entry's comparison and observation fields, matching configuration, an acyclic observed parent chain and coherent completeness. An absent or invalid frame does not establish source coverage. This internal cache is distinct from a public readiness read.

## Read API

The dedicated fronts read is not registered in this checkout. Use the [current provider-free diagnostics](review-scheduling.md#cli-and-mcp), stored [review workspace](review-workspace.md) and [retained operation status](review-operations.md#discovery-and-compact-status) for available facts; none starts a review merely by being read.

## Local assessment

Native admission evaluates current requirements, routes, evidence, closure, source and provider boundaries. The retained source frame alone does not establish readiness. Unknown or absent source stays unknown; timestamps describe observations rather than continuous checks. Use [review execution](review-execution.md), [round controls](review-round-controls.md) and [finding routes](review-routes.md) for the current rules. This checkout does not expose a dedicated per-channel front assessment response.

## Storage and recovery

Retained source observations do not bypass fresh-request or restore-resumption checks. See the matching [backup and restore contract](backups.md) for supported retained data; a stored frame is not proof of current endpoint availability.

## Browser use and proof

This checkout does not expose a dedicated browser fronts read or its associated badges. Use the current [browser implementation status](browser-experience.md#implementation-status) and [review workspace](review-workspace.md). A displayed queue position does not grant review or merge authority.

## Queue display during an operator stop

This checkout does not expose the donor dispatch-hold control or the associated front-read display. Inspect the [retained operation](review-operations.md#discovery-and-compact-status) for its actual state and reason. Do not infer a stopped provider from a local display.

## Independent queued priority

The dedicated queued-priority front response is not exposed by this checkout. Retained queue order and channel readiness are separate facts. Use [current scheduling diagnostics](review-scheduling.md#cli-and-mcp) and inspect the selected operation before deciding whether action is needed.
