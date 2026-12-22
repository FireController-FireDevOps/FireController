# Messages and handoffs

Read for message selection/paging, outgoing delivery state, quiet waits or worker handoff.

Read `inbox list` for pending messages, including open questions already seen. `inbox snapshot` uses the same default. Use CLI `--all` or MCP `unacknowledged:false` to include handled history. Use `--newest` or `newest:true` to start with the latest pending messages. Preserve the filters and order on continuation. Previews and snapshots leave receipt state unchanged. A full recipient read with write access clears a worker report. Controller notices retain their ordinary acknowledgement workflow.

Send a report by default, or use `--kind question` / `kind: "question"` to request an answer:

```sh
BOUND_LAUNCHER inbox send --kind question --to RECIPIENT_WORKER_ID --body 'Which revision should this use?' --key RETAINED_MESSAGE_KEY
```

Reply in the thread to answer (CLI `--reply-to MESSAGE_ID`, MCP `reply_to_message_id`). For an obsolete question, use `inbox ack MESSAGE_ID --close-reason REASON --key KEY` or pass `close_reason` to `inbox_ack`. The sender can see the outcome and any reason in `inbox delivery MESSAGE_ID` / `inbox_delivery_read`. Rediscover sent messages with `inbox sent` / `outbox_list`. Use one bounded `inbox wait` or `wait_for_messages` when the host supports background calls. Read the indicated job before acting and respect its scope and pause state.

Keep independently consumed waits in separate background calls. A host can deliver a notification before publishing a still-running execution cell's shared state: with `functions.exec`, `notify()` can arrive before that cell's `store()` becomes visible to another cell. Continue from the cursor in the returned result, or let the inbox-owning cell finish before reading its stored cursor. Grouping an inbox wait with a much longer review wait can otherwise reuse an older cursor and legitimately replay handled messages. A wait error ends that subscription: check the tool's error result (`isError` in MCP), surface the failure and retain the last successful cursor. A still-running wrapper cell is not proof of an active wait. Do not keep an inbox loop silently running on an error result or advance its cursor from that result; when available, start one new wait with the original saved cursor or read the bound-worker inbox. These are explicit read recovery actions, not automatic reconnect or permission to restart a host or change credentials.

If the wait returns `resync_required`, take `inbox snapshot` / `inbox_snapshot` for the same binding and filters, keep its `event_cursor`, and read the matching pending inbox pages. Resume the event wait from that event cursor, not the inbox pagination cursor. See the [message-event contract](../../../docs/message-events.md).

Bootstrap a new worker with pasteable text containing its bound connection, matching instructions, first reads and reply destination. Once it understands the tool, its actual app reply can prove identity and context checks. An unread app message cannot teach an unonboarded worker how to access its inbox. Report mismatches honestly rather than requiring a positive acceptance reply.

For worker retirement, load `workers retirement --help` and `workers retire --help` only when needed. The preview lists unfinished jobs and pending notes to resolve or reassign. It also lists pending messages that will move to the acting worker’s inbox or to the project contact when there is no acting worker.
