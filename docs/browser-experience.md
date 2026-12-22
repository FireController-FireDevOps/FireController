# Delivery and Project Website

## Implementation status

This checkout opens **Jobs** at the private project root. **Reviews** and **Project Map** are separate navigation entries. It has no Delivery overview, merge-head hero, dedicated stored-fronts read or per-PR scheduling pause control. The [complete historical donor design](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/browser-experience.md) preserves the original layout and qualification history; it describes a different runtime.

## Default Delivery homepage

Use Jobs to inspect current assigned and unassigned work, status, blockers and progress. Worker pause is an explicit coordination fact, not an indication of online presence. Workers and Inbox are separate operational views.

Use Reviews for the stored queue. Active, Recent, Finished and Merged views provide bounded selections; inspect the actual stored review, CI and mergeability facts. Jump to an active head uses the recorded queue rather than starting a provider operation. Recent contiguous merged blocks use known merge order; changing the display does not change the stored queue or invent a rank for an unloaded row. Keep source, review completion, CI and merge authorization distinct.

### Refresh and reading position

Use the normal project refresh and explicit queue continuation. A bounded page does not claim to sort unloaded history. Changing the loaded workspace never grants authority for an operation or turns an unknown source into a verified comparison.

## Delivery read contract

No Delivery overview read is registered here. The available [review workspace](review-workspace.md) is a stored, provider-free read, with explicit continuation and channel facts. It does not supply a dedicated current-front readiness result. Independent [source observations](review-fronts.md) do not grant admission or merge authority.

## Authored Markdown

Render supported Markdown with readable headings, prose, lists, quotes, code and safe links. Raw HTML, scripts and arbitrary remote embeds do not gain authority from stored text. Rendering does not change access, message acknowledgment, job state or review policy.

## Editorial Project page

Project Map exposes the current editorial and catalogue view. Its content can express project direction, initiatives and milestones without converting every entry to a job. Render the supported stored text and keep its deliberate order. The [project map contract](project-map.md) owns persisted shape, history and import boundaries.

A return point can remain editorial context. Actionable reminders belong on jobs or contextual notes, with links where useful. Do not automatically reclassify, import, deliver or resolve those records.

## Public and private use

The [public-site allowlist](public-site.md) controls what may be published. Private worker activity, job briefs, inboxes, reminders, credentials and captures remain private. Rendering an editorial record does not change publication authority.

## Observable acceptance

The private project root opens Jobs, with Reviews and Project Map separately available. Empty, blocked, paused, partial and failed states remain explicit. Stored queue/history reads and navigation do not start a provider request. Public display uses its own allowlist; operational data cannot become public because layout changes.

Match proof to the source/runtime actually checked. Historical donor browser checks do not establish current feature availability.

## PR history inspection

Current PR review history expands retained results and reports the supported accepted total, not an invented severity partition or round number. Snapshot, project and run identity scope detail reads. Preserve original comparison/source evidence and distinguish retained counts from current decisions. Current routed, deferred and obligation panels show their available retained facts; unresolved obligations do not disappear merely because another result completes.

## Surface hierarchy

The selected project and connection context remain visible. Use the current project selector, separate navigation entries and explicit review views. Queue rows show the PR number and title, stored status, observed head, CI and mergeability, run and attempt counts, and retained review history. Recent rows also show available queue position and parent hints. Open the [PR history detail](#pr-history-inspection) to see its observed head and base ref/SHA; neither view displays the changed-file count. These stored facts are not an independently verified merge-eligibility gate.

The [review scheduling release boundary](review-scheduling.md) applies: this checkout does not expose per-PR pause/resume controls. Do not look for the donor Scheduling card, Delivery hero or dedicated front badges.

### Current review channel pills

Hosted and CLI retained results use the known state and counts; pending or incomplete results must not be displayed as final. Preserve channel and comparison identity, known cooldowns and current held reasons. A prior stopped attempt is retained history, not proof that a newer request is stopped. Review counts, provider execution, source freshness and merge permission are separate.

## Proof records

Executed historical qualification and validation records are in [records/browser-experience.md](records/browser-experience.md). The named donor checkpoints retain their own evidence; use the current tree for release qualification.
