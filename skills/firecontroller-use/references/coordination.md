# Messages and handoffs

Read for message selection/paging, outgoing delivery state, quiet waits or worker handoff.

Use `inbox list --unacknowledged` or `inbox_list` with `unacknowledged: true` for pending messages; use `--unread` or `unread: true` for unseen messages. To include recorded Controller notice subjects, set `attention: true` on `inbox_list` when supported. The packaged `inbox_snapshot` does not take `attention`; it takes the same pending and unseen filters. Omit them to include handled history. These pages are oldest-first; preserve filters when continuing with the cursor. Read full bodies with `inbox thread CONVERSATION_ID` or `inbox_thread`; preview, snapshot and thread reads do not change receipts.

Send a message to an explicit active worker ID. Put a question in the body when you need an answer:

```sh
BOUND_LAUNCHER inbox send --to RECIPIENT_WORKER_ID --body 'Which revision should this use?' --key RETAINED_MESSAGE_KEY
```

Reply using CLI `--reply-to MESSAGE_ID` or MCP `reply_to_message_id`. As recipient, mark seen explicitly with `inbox seen MESSAGE_ID --key KEY` or `inbox_seen`, or acknowledge with `inbox ack MESSAGE_ID --key KEY` or `inbox_ack`. Acknowledgment also marks seen but does not record a closure reason. CLI `inbox delivery MESSAGE_ID` reads the stored receipt. Use a bounded `inbox wait` or `wait_for_messages` when the host supports background calls. Read the indicated job before acting and respect its scope and pause state.

Keep independently consumed waits in separate background calls. A host can deliver a notification before publishing a still-running execution cell's shared state: with `functions.exec`, `notify()` can arrive before that cell's `store()` becomes visible to another cell. Continue from the cursor in the returned result, or let the inbox-owning cell finish before reading its stored cursor. Grouping an inbox wait with a much longer review wait can otherwise reuse an older cursor and legitimately replay handled messages. A wait error ends that subscription: check the tool's error result (`isError` in MCP), surface the failure and retain the last successful cursor. A still-running wrapper cell is not proof of an active wait. Do not keep an inbox loop silently running on an error result or advance its cursor from that result; when available, start one new wait with the original saved cursor or read the bound-worker inbox. These are explicit read recovery actions, not automatic reconnect or permission to restart a host or change credentials.

If the wait reports `resync_required`, the saved event cursor has expired. Take a scoped `inbox snapshot` / `inbox_snapshot` for the same worker and filters, retain its `event_cursor`, and read the matching pending inbox pages. Read Controller notice pages separately through `inbox_list` with `attention: true` when supported. Resume the event wait from the new snapshot cursor, not an inbox pagination cursor or the expired cursor.

Bootstrap a new worker with pasteable text containing its bound connection, matching instructions, first reads and reply destination. Once it understands the tool, its actual app reply can prove identity and context checks. An unread app message cannot teach an unonboarded worker how to access its inbox. Report mismatches honestly rather than requiring a positive acceptance reply.

For worker retirement, load `workers retirement --help` and `workers retire --help` only when needed. The preview lists unfinished jobs and pending notes to resolve or reassign. It also lists unacknowledged messages, which block retirement and do not move to another inbox. Inspect the listed messages. Have the recipient acknowledge them, or have a project manager (or instance administrator) acknowledge on the recipient’s behalf with `inbox ack MESSAGE_ID --worker WORKER_ID --key KEY` or `inbox_ack` with `worker_id`. Ordinary project write access is not sufficient to acknowledge another worker’s messages; the acting identity stays unchanged. Refresh the preview after acknowledgment.

## Worker focus and pause

By default, focus and pause calls select the bound worker. To read or change a different worker in the same project, pass `worker_id` to the primary job or pause tool, or use `--worker ID` on the CLI. Keep your own acting identity. Use the selected worker’s focus or pause revision for a change.
