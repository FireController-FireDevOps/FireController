# Worker retirement

Retirement removes a worker from active lists, assignment choices and Delivery lanes. Its permanent ID, completed jobs, resolved notes, acknowledged messages, and focus and pause history remain available. Credential access follows the existing project credential controls. An active worker can reuse a retired worker's display name with its own ID and inbox.

An idle worker is not an abandoned one. Ask the person who runs the project before retiring a standing worker; retire a one-off worker when its job is done.

## Temporary and permanent workers

Choose Temporary or Permanent when adding a worker. For CLI creation and spawn, use `--worker-type temporary|permanent`. The HTTP and MCP requests call the field `worker_type`. Existing workers start untyped. Send `X-FC-Worker-Lifecycle: 1` on worker reads to receive `worker_type` for typed workers and `automatic` for automatic retirements. Older clients keep the original response shape. The worker's About page and the management list show the current type. Change it in About, with `workers type-set WORKER_ID --expect-type untyped|temporary|permanent --worker-type temporary|permanent --key KEY`, or with MCP `worker_type_set`.

FireController retires a temporary worker after its last open job ends or moves to another worker. If it has never had an open job, the clock starts at creation. Assigning or reopening a job stops eligibility until the worker has no open jobs again. Setting a different type and restoring a worker also restart the clock. The project setting `settings.workers.retirement_idle_seconds` defaults to 86,400 seconds (24 hours).

Active, blocked and parked jobs count as open work. A paused worker, project role holder, or the last active instance operator stays active. The same protection applies to permanent and untyped workers and to workers in archived projects. FireController checks those facts again in the retirement write.

Workers with no known chat can retire on the server. For a worker with a host-wake Codex claim, the managing host must verify the exact chat is idle through its Codex app server. A queued wake, running turn, stale claim, unavailable runtime, or unconfirmed launch defers retirement. For a launched worker the host must report a successful start and the worker must send its startup receipt. Other chat kinds stay active until a person retires them. The host helper uses the existing [chat archive](#host-chat-archive) when an automatically retired worker has an unshared Codex chat.

The retirement record identifies the automatic action and its reason. Pending messages and notes go to the active worker who started it, or to the active coordinator if the starter is unavailable. If neither is available, pending work keeps the worker active. Reassigned notes retain their text and revisions. A note attached to a completed job still assigned to the retiring worker moves to the destination's notes, and its previous revision retains the job link. Mistakes log notes stay available to the coordinator. A normal automatic retirement sends no lifecycle notice.

## Find workers by work and availability

Use `fc workers list --view management --limit 100`, MCP `workers_list` with `view: "management"`, or **Workers → Show → All work** when signed in. Without a view, the small directory and the website's inbox list stay as they are. Visitors keep the public list. A view covers active workers only. Use the same view and acting worker with each returned cursor.

Select a group instead of `management` to filter before paging. Each worker appears once, in the first applicable group.

| View | What puts a worker here |
| --- | --- |
| `paused` | The worker is paused. |
| `quiet` | An active job without a wait reached its [quiet time](job-state.md#who-is-working-on-it). |
| `working` | There is active work without a wait. |
| `waiting` | A job has a [recorded wait](job-state.md#who-is-working-on-it). Check the wait kinds and linked jobs. |
| `stopped` | Open work remains, all parked or blocked without a live wait. |
| `assigned` | No open jobs, but a project role or instance operator responsibility remains. |
| `free` | A permanent worker with no open jobs or roles, or an untyped worker with no one-off launch hint. |
| `blocked` | A finished candidate has pending notes or nowhere to forward messages. |
| `finished` | A finished candidate has no current retirement blockers. |

An idle temporary worker is a finished candidate. For an untyped worker, a successful [job launch](worker-wake.md#spawn-a-worker) with its original role brief is still a hint. Confirm the worker was a one-off before retiring it. Listing workers does not start a retirement. Use the worker’s About page or preview and retire one worker at a time.

Each management row includes open job counts by state, quiet jobs, the last job change, [observed client contact](worker-presence.md), pause, roles, pending notes and how many messages would move. Contact can be unknown after restart. Up to five open job IDs and five pending note IDs help with follow-up. The note link includes notes on completed jobs. `can_retire` checks work, notes, the last operator and message forwarding for the caller. It does not grant permission or imply that a worker should be retired. `chat_archive` identifies the responsible wake helper, a coordinator notice or neither. The PC still has to check that the chat is unshared.

In the private Workers list, open **Details** to see recent contact, the last job change, who handles the chat on retirement and direct links to up to five open jobs and five pending notes. Use the counts in the row to reach the full lists.

## Clear unfinished work

Assigned jobs in active, blocked or parked state and pending notes attached to the worker or its assigned jobs block manual retirement. Complete or reassign the jobs, and resolve or reassign the notes. Open [mistakes log](notes.md#mistakes-log) entries don't block it. The preview returns exact counts and up to twenty IDs in each blocker group, plus the same information in `messages_to_forward` for pending messages. Retirement checks the current work again in its write transaction. The last active [operator](instance-health.md) cannot retire (`409 last_operator`), because instance health alerts would then reach nobody; set another operator first. New assignments, reopened jobs, pending-note targets and message delivery require an active worker.

## Forward pending messages

The retirement transaction moves each unacknowledged incoming message to the acting worker's inbox. If the caller has no worker identity or is retiring itself, the destination is the active project coordinator. When forwarding requires a coordinator, select a different active worker for that role before retiring the worker. A missing destination leaves the worker and its messages in place.

Each message keeps its ID, sender, body, conversation, reply link, original time and kind. Moving the recipient on the existing message preserves conversation roots, replies and direct references. The new recipient gets an unread receipt and a normal `message.sent` event for that delivery. Replaying retirement with the same key returns the original receipt. Each forwarding event retains the former recipient and the retiring principal, with the worker identity when present. The inbox, selected message read and conversation show the latest transfer as `forwarded_on_retirement`. Controller notices retain their origin and existing HTTP opt-in. Forwarded messages follow the [usual pending rules](local-api.md#durable-messages), including notices previously suppressed by the Controller attention rules. Handled messages stay with the retired worker. Original delivery and receipt events remain available through the retained history.

## Messages sent after retirement

A new message to a retired worker, including a reply to one of its earlier messages, is refused with `409 worker_retired`. Nothing is stored, forwarded or woken, so the sender has to send it again to an active worker or to a [role](project-roles.md). Only a reply to a [message from a page](page-questions.md#replying) is still accepted, because its sender is a worker that starts out retired.

## Host chat archive

An installed `fc-wake` with an existing manager profile and a configured project checkout observes worker retirement and restoration for that project. It archives a retired worker's local Codex chat with a host-wake claim after confirming the claim still belongs to the retired worker and no active worker in the host's visible project inventory claims the same chat. Existing retired workers establish the initial baseline. The helper records its archive intent locally and unarchives its own archives when a worker returns with the same claim. FireController keeps its worker and job history independently of the host chat.

## Chat lifecycle notice

FireController and the host helper use the wake location kind and host-wake enrollment to determine who handles chat archives. For other wake locations, FireController sends one Controller inbox notice to the active [project coordinator](project-roles.md#contract) in the retirement or restore transaction. The notice includes the worker name and ID and the exact wake location kind and target. It asks the coordinator to archive or restore the chat if their client allows. FireController skips the notice when the worker has no wake location or the coordinator role is vacant or held by that worker. This delivery is independent of the project coordinator feed setting.

## Agent and browser operations

Use `workers retirement WORKER_ID` to preview and `workers retire WORKER_ID --key KEY` to retire with project-write permission. MCP exposes `worker_retirement_read` and `worker_retire`. In the browser, open the worker's retirement panel to see how many jobs, notes and messages are in the way, each linking to its list. Use `workers list --include-retired` or the browser archive view for retired workers. Keep the original key after an uncertain mutation outcome.

The API uses `GET /api/v1/projects/{project_id}/workers/{worker_id}/retirement` for preview and `POST` to the sibling `/retire` route with an empty JSON object and explicit idempotency key. A successful retirement returns the retained worker ID, revision two and `retired`. A separate request for an already retired worker returns `unchanged`. A `worker_retirement_blocked` response includes the current job and note blocker handles. A project reader can inspect an inbox. Only the bound recipient can change a message's seen or acknowledged state.

## Proof

The behaviour register links the local scenario proving forwarding with project-write permission, retained acknowledgements and the incoming event. Focused checks cover a workerless caller using the project coordinator, a missing coordinator, rollback and replay, retained snapshot validation, and transactional chat lifecycle notices. Installed notice delivery and the coordinator's client action are qualified with the deployment.
