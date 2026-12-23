# Stored Review Fronts

Native selection retains bounded source observations for internal admission and retry logic. Inspect [lane diagnostics](review-scheduling.md#cli-and-mcp) and [retained operation status](review-operations.md#discovery-and-compact-status) for current evidence; do not infer a review front from the first open merge head or retained counts.

## Purpose and authority

Hosted and CLI source assessment are separate. The native queue-selection evaluator owns current ordering and holds; an observation or a stored queue position does not reserve capacity, authorize dispatch, establish CI readiness or permit a merge. Actual requests acquire fresh source facts for live candidates and their comparison dependencies under the ordinary admission path. See [review execution](review-execution.md) and the [review routing contract](review-routes.md#source-and-receiving-authority).

## Bounded source cache

The native selector retains at most one source frame per project and channel, bound to the repository and configuration revision. The frame records a check time, an ordered prefix, completeness and any source refusal. Each entry retains source comparison identity, state, head/base/ref, effective parent, changed-file count, source observation time and whether the entry was visible in the stored workspace. Titles, captures, credentials and historical bodies are not part of the frame.

The retained canonical prefix is capped at 128 KiB. An Auto-derived selection order can be retained with its prefix only when it is a complete permutation of the configured queue and differs from the stored order. Validation requires every retained entry's comparison and observation fields, matching configuration, an acyclic observed parent chain and coherent completeness. An absent or invalid frame does not establish source coverage. This internal cache is distinct from a public readiness read.

## Local assessment

Native admission evaluates current requirements, routes, evidence, closure, source and provider boundaries. The retained source frame alone does not establish readiness. Unknown or absent source stays unknown; timestamps describe observations rather than continuous checks. Use [review execution](review-execution.md), [round controls](review-round-controls.md) and [finding routes](review-routes.md) for the current rules.

## Storage and recovery

Retained source observations do not bypass fresh-request or restore-resumption checks. See the matching [backup and restore contract](backups.md) for supported retained data; a stored frame is not proof of current endpoint availability.
