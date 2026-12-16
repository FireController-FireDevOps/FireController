# Worker delivery console

The console complements the project Delivery board with one read of an active worker. It shows the current recorded primary focus and paused state, assigned open work with recorded wait reasons where present, and a short history of focus and pause changes. It does not infer that a worker is online or that a wake, message, or review reached an external service.

`GET /api/v1/projects/{project_id}/workers/{worker_id}/delivery` uses the existing project read permission and exact worker identity. It does not change any state or query providers. Both collections show at most twelve rows; a "more" marker means the view is intentionally partial. Blocked work precedes other open jobs so a full active list cannot hide recorded waits. The history is merged from bounded recent slices of the worker's focus and pause revision streams. It omits actor and credential identities, historical reasons and payloads, job briefs, and private wake receipts.
