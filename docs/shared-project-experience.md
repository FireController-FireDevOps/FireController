# Shared project experience

## Delivery status

This checkout supports instance-unique project handles, authenticated alias resolution, revisioned job summaries and linked publication selections. Public and private browser navigation remain separate. Use `/public/{slug}` for a published anonymous project. `/projects/{handle}` opens the private connection flow rather than an anonymous publication; successful sign-in navigates to `/projects/{projectId}` using the opaque project ID. The [browser guide](browser-guide.md#connect-and-navigate) and [public site](public-site.md#anonymous-transport-and-retention) own the current executable behavior and qualification limits.

## Project handles and addresses

Each project has an instance-unique lowercase human-readable handle. Existing opaque project IDs remain unchanged as resource, profile, grant, cursor and foreign-key identities. An authenticated project read exposes its handle. The browser accepts a handle or an existing ID at sign-in, resolves it under the supplied credential, then stores the canonical opaque identity in its private session. Credentials never appear in URLs. Display-name changes do not implicitly rename the handle.

Project creation accepts an optional explicit handle. Otherwise derive it from the display name, falling back to a bounded stable generated handle if necessary. Explicit collisions refuse; automatic derived collisions receive deterministic unique suffixes. Before upgrading a database with retained projects, verify on the stopped source that canonical handle bindings already exist under `schema:project_handles=1`, as described in [Hosting](hosting.md). Startup refuses missing schema and incomplete bindings; it does not backfill handles. Private records remain protected when resolving names; a handle grants no access. Publication slugs, project handles and retained project IDs cannot claim another project's reserved address.

## Browser navigation

The anonymous public route mounts a separate public browser and uses only approved public content, without the private session or query cache. The authenticated workspace uses opaque project IDs in its routes and presents jobs, workers, inbox, reviews, project map and notes separately. A published project has a sign-in link to the private workspace; publication remains opt-in. Private edits never implicitly publish new editorial text.

## Job summary and private brief

Each job may have one optional authored summary attached to it, separate from its detailed private brief. The summary has its own revision and retained history; its title and body are deliberately authored. It is private until selected for publication. Private job edits do not revise the summary. The API supports explicit summary reads and guarded writes using current job and summary revisions and explicit idempotency keys. Normal job/status/brief reads and writes remain compatible. Full private job detail can reveal the optional summary; compact job lists do not expose its body. A missing summary never becomes an anonymous excerpt of the private brief.

## Linked public content

A private publication manifest can select jobs by stable job ID and an exact retained summary revision, with an explicitly chosen public key. The public card uses that selected title/body; its ordinary status may follow the enrolled job. Later summary or brief edits do not silently replace published prose. Existing generic editorial cards remain useful for content with no operational source; they are not required duplicate job descriptions. A selected worker lane can derive its headline and milestones from selected job summaries. Worker labels and any automatic assignment exposure require explicit selection.

A manifest can also select an exact existing project-map entry revision. Reuse its approved narrative instead of requiring another description; exclude private triggers, import provenance and private operational references. Explicit preview shows the resulting anonymous fields and destinations. The service keeps source IDs/revisions only in authenticated configuration; public output contains public keys and safe selected content. Publication approval remains administrative, while ordinary agents can prepare summaries within their existing project-write permission. Publishing source references must preserve the existing anonymous history, event isolation, unpublish and backup contracts.

Review finding text remains captured from providers and private by default. Counts, progression and deterministic checkpoint comments stay derived. This change adds no mandatory second finding summary and grants no provider request or review permission.

## Efficient agent use

Use briefs for standing instructions, checklists for remaining steps and one current progress record for material changes. Do not restate each routine action across every surface. The worker doing a task can propose its summary/update with its result; the orchestrator checks and records it without spawning a separate summarization pass for every edit. These are optional workflow habits, not server-enforced rituals.

## Installation and handover

The human hands the orchestrator a self-contained text handover before expecting tool use. It includes the bound command, local/repository documentation, first reads, reply example and permission/pause boundaries. The orchestrator prepares separate pasteable handovers for its workers. Native messages are the subsequent acknowledgment proof, not the way an unonboarded worker learns how to open its inbox. Verify discovery and connectivity through the active host; do not infer another worker's handover from a successful local or historical check. Preserve project-specific review pauses and do not resume worker processes implicitly.
