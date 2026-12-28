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

Use `fc workers list --view management --limit 100` or filter by `working`, `quiet`, `waiting`, `paused`, `stopped`, `assigned`, `free`, `finished` or `blocked`. The last two groups are possible one-off workers with no unfinished jobs or roles. `blocked` means they cannot yet retire. Never decide from a name or last contact alone.

Preview with `fc workers retirement WORKER_ID`. It gives exact counts and up to 20 IDs each for unfinished jobs, pending notes and messages to forward. Check assigned jobs even if completed for pending notes. Use `fc workers retire WORKER_ID --key KEY` when clear. Reuse the exact request and key after an uncertain result. For self-retirement or a caller without a worker, forwarding requires a different active coordinator.

Use `fc workers restore WORKER_ID --key KEY` with a new key to restore. The configured PC wake helper restores only chats it archived itself with the same claim. For locations outside its care, the coordinator can archive or restore manually if the client allows. No notice goes out without a wake location or a different active coordinator.
