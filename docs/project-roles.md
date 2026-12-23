# Project roles

Do not infer access or delivery from a role name. A recognized complete retained
role ledger can affect eligible current notice routing. See the [current PR
notice contract](review-notifications.md#one-owner-per-notice) for follower selection.

## Addressing

Send authorized messages to the exact active `recipient_worker_id` in the
selected project, as documented in [Durable messages](local-api.md#durable-messages).
Read a job's current assignee before addressing that worker. Attaching a
note to a job does not send a message or wake a worker.
