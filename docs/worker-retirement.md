# Worker retirement

Retirement removes a worker from active lists, assignment choices and Delivery lanes. Its permanent ID, completed jobs, resolved notes, acknowledged messages, and focus and pause history remain available. Credential access follows the existing project credential controls. An active worker can reuse a retired worker's display name with its own ID and inbox.

## Clear unfinished work

Assigned jobs in active, blocked or parked state and pending notes attached to the worker or its assigned jobs block retirement. Complete or reassign the jobs, and resolve or reassign the notes. The preview returns exact counts and up to twenty IDs in each blocker group, plus the same information in `messages_to_forward` for unacknowledged messages. Retirement checks the current work again in its write transaction. New assignments, reopened jobs, pending-note targets and message delivery require an active worker.

## Forward pending messages

The retirement transaction moves each unacknowledged incoming message to the acting worker's inbox. If the caller has no worker identity or is retiring itself, the destination is the active project contact addressed as `project`. When forwarding requires a contact, select a different active worker for that role before retiring the worker. A missing destination leaves the worker and its messages in place.

Each message keeps its ID, sender, body, conversation, reply link, original time and origin. Moving the recipient on the existing message preserves conversation roots, replies and direct references. The new recipient gets an unread receipt and a normal `message.sent` event for that delivery. Replaying retirement with the same key returns the original receipt. Each forwarding event retains the former recipient and the retiring principal, with the worker identity when present. The inbox, selected message read and conversation show the latest transfer as `forwarded_on_retirement`. Controller notices retain their origin and existing HTTP opt-in. Forwarded notices stay visible in pending views until acknowledged, including notices previously suppressed by the Controller attention rules. Acknowledged messages stay with the retired worker. Original delivery and receipt events remain available through the retained history.

## Host chat archive

An installed `fc-wake` with an existing manager profile and a configured project checkout observes worker retirement and restoration for that project. It archives a retired worker's local Codex chat after confirming the claim still belongs to the retired worker and no active worker in the host's visible project inventory claims the same chat. Existing retired workers establish the initial baseline. The helper records its archive intent locally and unarchives its own archives when a worker returns with the same claim. FireController keeps its worker and job history independently of the host chat.

## Claude chat handoff

When a worker with a `claude` or `routine` wake claim is retired or restored, FireController sends one Controller inbox notice to the active [project contact](project-roles.md#contract) in the same transaction. The notice asks the contact to run `archive_session` on retirement or `unarchive_session` on restoration and includes the worker name, ID and exact wake target. A `claude` target is the claimed Claude Code session ID. A `routine` target is a `trig_` identifier for the routine pinned to the session. The contact can resolve these identifiers to the Claude.ai session when needed. If the contact role is vacant or held by the transitioning worker, FireController skips the handoff. This delivery is independent of the project contact feed setting.

## Agent and browser operations

Use `workers retirement WORKER_ID` to preview and `workers retire WORKER_ID --key KEY` to retire with project-write permission. MCP exposes `worker_retirement_read` and `worker_retire`. In the browser, open the worker's retirement panel to see blocker links and messages to forward. Use `workers list --include-retired` or the browser archive view for retired workers. Keep the original key after an uncertain mutation outcome.

The API uses `GET /api/v1/projects/{project_id}/workers/{worker_id}/retirement` for preview and `POST` to the sibling `/retire` route with an empty JSON object and explicit idempotency key. A successful retirement returns the retained worker ID, revision two and `retired`. A separate request for an already retired worker returns `unchanged`. A `worker_retirement_blocked` response includes the current job and note blocker handles. A project reader can inspect an inbox. Only the bound recipient can change a message's seen or acknowledged state.

## Proof

The behaviour register links the local scenario proving forwarding with project-write permission, retained acknowledgements and the incoming event. Focused checks cover a workerless caller using the project contact, a missing contact, rollback and replay, retained snapshot validation, and transactional Claude chat notices. Installed notice delivery and the contact's Claude.ai action are qualified with the deployment.
