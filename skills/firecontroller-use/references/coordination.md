# Messages and handoffs

Read for message selection, paging, outgoing delivery, quiet waits or handoffs. For a long-running chat, see [claiming wakes](wakes.md).

Read `inbox list` for pending messages, including open questions already seen. `inbox snapshot` uses the same default. Use CLI `--all` or MCP `unacknowledged:false` to include handled history. Use `--newest` or `newest:true` to start with the latest pending messages. Preserve the filters and order on continuation. Previews and snapshots leave receipt state unchanged. A full recipient read with write access clears a worker report. Controller notices retain their ordinary acknowledgement workflow.

Send a report by default, or use `--kind question` / `kind: "question"` to request an answer:

```sh
BOUND_LAUNCHER inbox send --kind question --to RECIPIENT_WORKER_ID --body 'Which revision should this use?' --key RETAINED_MESSAGE_KEY
```

Reply in the thread to answer (CLI `--reply-to MESSAGE_ID`, MCP `reply_to_message_id`). For an obsolete question, use `inbox ack MESSAGE_ID --close-reason REASON --key KEY` or pass `close_reason` to `inbox_ack`. The sender can see the outcome and any reason in `inbox delivery MESSAGE_ID` / `inbox_delivery_read`. Rediscover sent messages with `inbox sent` / `outbox_list`. Use one bounded `inbox wait` or `wait_for_messages` when the host supports background calls. Read the indicated job before acting and respect its scope and pause state.

Keep independent waits separate. Follow [message wait recovery](../../../docs/message-wait.md#recovering-a-background-wait) if a cursor appears stale or a subscription ends.

If the wait returns `resync_required`, take `inbox snapshot` / `inbox_snapshot` for the same binding and filters, keep its `event_cursor`, and read the matching pending inbox pages. Resume the event wait from that event cursor, not the inbox pagination cursor. See the [message-event contract](../../../docs/message-events.md).

Bootstrap a new worker with pasteable text containing its bound connection, matching instructions, first reads and reply destination. Once it understands the tool, its actual app reply can prove identity and context checks. An unread app message cannot teach an unonboarded worker how to access its inbox. Report mismatches honestly rather than requiring a positive acceptance reply.

For worker retirement, load `workers retirement --help` and `workers retire --help` only when needed. The preview lists unfinished jobs and pending notes to resolve or reassign. It also lists pending messages that will move to the acting worker’s inbox or to the project coordinator when there is no acting worker.
