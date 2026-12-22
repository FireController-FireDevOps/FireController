# Project roles

## Implementation status

The daemon does not expose project role management in this checkout. There is
no supported role setup workflow, role command group or role MCP tool.
Do not infer access or delivery from a role name.

See the [current PR notice contract](review-notifications.md#one-owner-per-notice)
for follower selection and the limits of retained role-based routing.

Full role management, addressing, retirement and contact-feed details are
retained in the [historical donor contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/project-roles.md),
not supported setup instructions for this checkout.

## Contact feed

No role or contact-feed setup is exposed here. A recognized complete retained
role ledger can affect eligible current notice routing; verify that separately
from role configuration or new assignments.

## Addressing

Send authorized messages to the exact active `recipient_worker_id` in the
selected project, as documented in [Durable messages](local-api.md#durable-messages).
Read a job's current assignee before addressing that worker. Role, project and
job aliases are not supported message addresses in this checkout. Attaching a
note to a job does not send a message or wake a worker.
