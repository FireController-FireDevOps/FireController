# Worker Pause State

## Implementation status

The worker-pause API, storage, typed client, CLI and MCP adapters are implemented. Focused normal/race tests, full combined validation and actual packaged proof pass at the checkpoints below. Read-only [worker browser views](browser-coordination.md) expose current pause and explicit history; that owner records their separate proof. [Primary focus](worker-focus.md) and ordinary job status already work independently.

## Explicit state

A worker has an explicit paused flag within its project, an optional short reason and an independent revision. The initial state is `{worker_id, revision:0, paused:false, reason:""}`. Pausing records a coordination choice; it does not stop an agent, deny mutations, change job status or assignment, clear primary focus, acknowledge messages, or pause review execution. New assignments, progress writes, reconnects and ordinary restarts preserve the pause. Resuming explicitly clears the flag and reason without changing jobs.

A reason is valid UTF-8, at most 1024 bytes and contains no control characters except newline and tab. A paused worker may have an empty reason. An unpaused replacement requires an empty reason. Reasons remain private project data and are not included in compact events. Pause does not infer presence or resume an agent automatically. A caller can separately update [current job progress](job-state.md) through the ordinary guarded job update; that does not change the worker pause.

## API and history

Routes are relative to `/api/v1/projects/{project_id}/workers/{worker_id}`.

| Endpoint | Request or result |
| --- | --- |
| `GET /pause` | Current `{worker_id, revision, paused, reason}` only. |
| `PUT /pause` | Required `expected_revision`, `paused` and `reason`; returns `{id, revision, outcome}`. |
| `GET /pause/history` | Explicit newest-first `{items, cursor?, has_more}`, default 20 and maximum 100. |

Every field is explicit; missing/null fields, unsupported fields, malformed identities and guards outside zero through `MaxInt64-1` fail before mutation. Project read/write grants govern access; the target worker is independent of the authenticated worker attribution. Missing targets return `worker_not_found`. A stale guard returns HTTP 409 `worker_pause_revision_conflict` with `details.current_revision`, including zero.

A changed replacement atomically stores current state, advances its revision, appends immutable history and one compact `worker.pause_changed` event, and retains the explicit-key receipt. An identical replacement returns `outcome:"unchanged"` at the current revision with only a receipt. Current authorization governs exact-key replay; it returns the original receipt without repeating effects. Revision order defines history. History entries retain `worker_id`, `revision`, `paused`, `reason`, `actor_id`, `actor_worker_id` and `created_at`. Event data contains the worker and paused boolean, never the reason. Existing principal/project/instance/route/worker-bound paging applies.

This slice adds jobs schema five with `worker_pause_state` and `worker_pause_history`, retaining supported older job schemas in backup inspection and inactive restore. Exact column definitions, primary keys and foreign keys must be validated before restore writes. Startup migration creates empty tables without modifying existing jobs, focus, receipts, events or identity.

## Bound tools and presentation

By default these commands and tools target the worker in your profile. Use `--worker WORKER_ID` in the CLI or `worker_id` in MCP to select another worker in the same project for a read, replacement or history page. The project, permissions and acting worker stay the same. Use the target worker's revision for a replacement.

Typed client operations read, replace and page history. CLI commands are `workers pause-state`, `workers pause-history`, `workers pause --reason TEXT --expect-revision N --key KEY`, and `workers resume --expect-revision N --key KEY`. `--reason` is explicit for pause, including an empty string. MCP tools are `worker_pause_read`, `worker_pause_replace` and `worker_pause_history`; replacement requires the same full state as the API. Strict validation precedes credential/network access, the existing five-second total budget applies, and uncertain responses recover with the original key. Reads perform no provider work, durable writes, automatic history reads or message acknowledgments.

CLI and MCP `doctor` verify the instance and read the bound worker through the existing worker read. In this checkout, the result does not include the retained worker pause. Read it explicitly with `workers pause-state` (CLI) or `worker_pause_read` (MCP). A pause is coordination information and does not make a successful doctor result permission to resume.

The explicit [worker-details browser view](browser-coordination.md) reads pause and its reason without inferring agent presence or changing job presentation. History is deliberately opened and cursor-paged. Routine project and worker lists do not add one automatic pause request per worker.

## Required proof

Functional proof covers default state, pause/reason correction/resume, no-op, stale and racing replacements, changed-key conflict, original-key replay after later changes and restart, authorization/revocation/cross-project isolation, target versus actor attribution, bounded history and cursor binding, revision overflow, and atomic rollback. Jobs, primary focus, messages and review settings must remain unchanged. A new assignment and ordinary progress while paused must retain the pause. Backup/inspection/inactive restore preserve current state and history; malformed current/history schemas fail before writes. Actual CLI and official-SDK MCP calls must exercise the API, including a committed response lost across adapters and a zero-revision conflict. Browser, installed-site, model-host and fleet behavior require their separate proof.

## Proof records

Executed proof, QA and validation records for this contract are in [records/worker-pause.md](records/worker-pause.md).
