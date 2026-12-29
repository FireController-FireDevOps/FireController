# Worker role brief

## Implementation status

Role briefs have a scoped API, explicit typed CLI/MCP reads and writes, and an editor in the private worker management panel.

## Contract

Each worker has one free-text role brief: who the worker is and how it works. It holds standing instructions the human gives the worker, such as what it is responsible for or what to push back on, so they survive a chat's context. There are no enforced sections; the worker keeps it tidy and may use light headings such as "Who I am" and "How I work".

`GET /api/v1/projects/{project_id}/workers/{worker_id}/role-brief` (read access) returns `{worker_id, revision, body, updated_at}`, with optional `updated_at`; revision 0 means none has been written, the body is empty and the timestamp is omitted. `PUT` on the same path (write access, `Idempotency-Key` required) takes `{expected_revision, body}` and replaces the whole text. The body is UTF-8 of at most 8 KiB; only TAB and newline controls are allowed. A revision conflict returns `409 role_brief_revision_conflict` with `current_revision`. Writing the current text again is `unchanged`. The current value lives in `worker_role_briefs` (jobs schema 14) with the acting principal and worker.

CLI and MCP `doctor` include the bound worker’s role brief when readable. A missing or unreadable brief does not prevent checking the pause state. Read the brief directly to diagnose an omission.

MCP `worker_role_read` and `worker_role_replace`, and CLI `workers role` and `workers role-set --expect-revision N (--body TEXT | --body-file PATH) --key KEY`, take an optional same-project worker (`worker_id`, `--worker`). Read the brief explicitly after starting a chat; the existing doctor identity handshake remains unchanged. The brief is coordination context, never authorization.
