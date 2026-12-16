# Inbox workflow read-before-write

The read-only delivery endpoint has an explicit `include_workflow=true` projection.
It adds the stored kind, question state/close reason when present, and the recipient
receipt revision. The ordinary delivery response stays unchanged. Receipt state
and question state are independent; an acknowledgement does not answer a question.

Use `fc inbox delivery MESSAGE_ID` for this explicit selected read. It can
identify a Controller notice without pretending a worker sent it. A server
without the opt-in read reports an error; use the existing inbox list or
thread on that server rather than treating missing workflow state as a report.

This read step does not enable question messages, change receipt actions, introduce
new routes or alter the database. Startup validates the installed Inbox schema
and outbox projection; those checks are not a report-only content scan.
Snapshot and V7 cutover validation still reject retained question rows.
Passing startup validation therefore does not establish rollback or restore
compatibility.

Before enabling writes, deploy and qualify version-aware reads/retention for
inbox, outbox, conversation, replay, backup, restore, browser, CLI and MCP. Preserve
the legacy default response and existing authority. Prove a fresh and retained
report database on the reader-compatible build, then exercise explicit reply
(answer) and explicit close on an isolated copy with normal existing authorization.
Prove backup/restore of open, answered and closed questions and independent
recipient receipts, including replay, duplicate retries and pending results.

The first retained question changes the rollback floor: the previous report-only
build cannot read that operational database. Keep write activation separate with a
tested compatible rollback build and pre-activation backup; never downgrade a
database containing questions to a report-only writer. Workspace owns the eventual
route/link integration; the delivery views must retain the same authorization.
