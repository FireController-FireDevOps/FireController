# Worker Pause State

## Implementation status

The worker-pause API, storage, typed client, CLI and MCP adapters are implemented. Focused normal/race tests, full combined validation and actual packaged proof pass at the checkpoints below. Read-only [worker browser views](browser-coordination.md) expose current pause and explicit history; that owner records their separate proof. [Primary focus](worker-focus.md) and ordinary job status already work independently.

## Explicit state

A worker has an explicit paused flag within its project, an optional short reason and an independent revision. The initial state is `{worker_id, revision:0, paused:false, reason:""}`. Pausing records a coordination choice; it [asks a working chat to finish up](#what-the-paused-worker-is-told) but does not stop an agent by force, deny mutations, change job status or assignment, clear primary focus, acknowledge messages, or pause review execution. New assignments, progress writes, reconnects and ordinary restarts preserve the pause. Resuming explicitly clears the flag and reason without changing jobs.

A reason is valid UTF-8, at most 1024 bytes and contains no control characters except newline and tab. A paused worker may have an empty reason. An unpaused replacement requires an empty reason. Reasons remain private project data and are not included in compact events. Pause does not infer presence or resume an agent automatically. A caller can separately update [current job progress](job-state.md) through the ordinary guarded job update; that does not change the worker pause.

## What the paused worker is told

When someone else pauses a worker whose chat is working, the chat gets one message: "FireController is asking you to pause. Please finish up what you're doing, note on your job where you got to, and stop." The pause reason follows when there is one. The words are the same for every provider, and nothing is stopped by force.

- **Working chat:** the [wake helper](worker-wake.md#waking) adds the message to the running turn, where the chat sees it at its next step. It does not wait for the settle time, quiet hours or the least time between wakes.
- **Sleeping chat:** it is not woken and not told. The message is never queued, so it can't start a turn later. If the working Claude session disappears before delivery, the helper does not restart it. If the helper knows it could not send the notice to a working session, it can try twice more at five-second intervals. Each attempt checks the pause and the chat again. A lost reply after a completed write does not trigger an immediate retry.
- **Not told:** a Codex chat outside the shared Codex app-server, or in a turn Codex won't add to; a claude.ai routine; a ChatGPT dot. FireController can't see whether these are working, or can't reach the running turn. They finish their current turn and are then not woken. A Claude Code session that is idle while a background task runs counts as sleeping.
- **Pausing yourself:** a worker that pauses itself gets no message.
- **While paused:** later messages and ready jobs wait. `doctor` shows the pause, so a chat can check the request.
- **Resuming:** messages still pending wake the worker again, including any that arrived during the pause. When someone else resumes it, its most recently updated active job is announced as ready again, so the worker goes back to it.

The pause change appends `worker.pause_requested` or `worker.resumed` for the wake feeds. Only readers that send `X-FC-Wake-Pause: 1` receive them, because older helpers refuse unknown event types. An older helper keeps working without the message.

## What senders are told

Giving work or a message to a paused worker is accepted. The receipt then carries `worker_notice`: `{worker_id, state, reason?, message}`. `state` is `paused` with the pause reason, or `no_wake_location` when [nothing can wake the worker](worker-wake.md): it has no wake location, no live [event subscription](remote-mcp.md#events) and no launch still starting. `message` says in words what that means and, for a job, suggests giving it to another worker.

- Creating a job for the worker, moving a job to it, or changing the status of its unfinished job returns the notice. Other job edits do not.
- Sending or replying to the worker returns it for a worker ID, `role:NAME`, `coordinator` and `job:JOB_ID` alike.
- [Sending a message from a page](page-questions.md) returns it when the job's agent, or the project's coordinator, is paused or cannot be woken.
- A worker writing to itself gets none.

The HTTP API returns the notice only to a request with the header `X-FC-Worker-Notice: 1`. Older clients refuse unknown fields, so they would report a delivered message as uncertain and send it again. The CLI, MCP and browser send the header, and the browser shows the message after a send. The paused and missing-location notices come from the original receipt, so replaying it does not reflect a later resume.

A message send can also return `out_of_usage` for a [Codex worker waiting for usage](computer-health.md#codex-usage). FireController checks this again on replay so the warning disappears when usage returns. The website shows this warning beside the recipient and refreshes it while the page is open.

An active job that stops moving on a paused worker [alerts the project's coordinator](job-state.md#quiet-work) instead of that worker. Pausing is not a way to stop work that cannot proceed: park the job, record what it waits on, or give it to another worker.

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

Typed client operations read, replace and page history. Profile-bound CLI commands are `workers pause-state`, `workers pause-history`, `workers pause --reason TEXT --expect-revision N --key KEY`, and `workers resume --expect-revision N --key KEY`. `--reason` is explicit for pause, including an empty string. MCP tools are `worker_pause_read`, `worker_pause_replace` and `worker_pause_history`; replacement requires the same full state as the API. Tool calls inherit project/worker from the private profile. Strict validation precedes credential/network access, the existing five-second total budget applies, and uncertain responses recover with the original key. Reads perform no provider work, durable writes, automatic history reads or message acknowledgments.

CLI and MCP `doctor` include a required `worker_pause` object with the bound worker’s exact current `{worker_id, revision, paused, reason}`, including revision zero and explicit false/empty values. This exposes a retained pause during the existing startup identity check. After instance verification, the client reads the existing authorized pause endpoint, which also verifies worker existence, instead of making a separate worker read. There is still one domain read, with the existing validation and total command budget; no extra startup call, history read, mutation or provider work is required. A pause is coordination information and does not make a successful doctor result permission to resume.

The explicit [worker-details browser view](browser-coordination.md) reads pause and its reason without inferring agent presence or changing job presentation. History is deliberately opened and cursor-paged. Routine project and worker lists do not add one automatic pause request per worker.

## Required proof

Functional proof covers default state, pause/reason correction/resume, no-op, stale and racing replacements, changed-key conflict, original-key replay after later changes and restart, authorization/revocation/cross-project isolation, target versus actor attribution, bounded history and cursor binding, revision overflow, and atomic rollback. Jobs, primary focus, messages and review settings must remain unchanged. A new assignment and ordinary progress while paused must retain the pause. Backup/inspection/inactive restore preserve current state and history; malformed current/history schemas fail before writes. Actual CLI and official-SDK MCP calls must exercise the API, including a committed response lost across adapters and a zero-revision conflict. Browser, installed-site, model-host and fleet behavior require their separate proof.

## Proof records

Executed proof, QA and validation records for this contract are in [records/worker-pause.md](records/worker-pause.md).
