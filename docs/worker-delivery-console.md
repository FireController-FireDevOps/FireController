# Worker delivery console

The console complements the project Delivery board with one read of an active worker. It shows the current recorded primary focus and paused state, assigned open work with recorded wait reasons where present, and a short history of focus and pause changes. It does not infer that a worker is online or that a wake, message, or review reached an external service.

`GET /api/v1/projects/{project_id}/workers/{worker_id}/delivery` uses the existing project read permission and exact worker identity. It does not modify jobs, focus, or pause state, and it does not query providers. As with other project reads, an authorized worker session may register its usual in-memory contact observation. No query fields or pagination parameters are supported.

| Condition | Response |
| --- | --- |
| A query field is supplied or URL query encoding is invalid | `400 invalid_query` |
| The worker identifier is invalid | `400 validation_failed` |
| The worker does not exist in this project, including a worker belonging to another project | `404 worker_not_found` |
| The worker is retired in this project | `409 worker_retired` |
| Required retained state is missing or malformed | `500 storage_unavailable` rather than a partial snapshot |

The normal project authorization check still applies before worker lookup. A caller without access to the project does not receive this worker snapshot. If no primary focus or pause is recorded, the snapshot shows no primary job or an unpaused worker, respectively.

Both collections show at most twelve rows. Their respective `jobs_have_more` and `activity_has_more` flags identify partial views. The API selects and returns jobs by status priority (blocked, active, then parked), then by job ID within each status, not by time. The console moves the primary job to the front if it is in that list and otherwise shows a separate link to it. The remaining jobs keep their API order. Any of these open statuses can show the latest valid recorded wait reason. The preview contains at most 240 UTF-8 bytes without splitting a character; `blocker_truncated` indicates when it is shortened. An empty `blocker` means no reason was recorded.

Activity samples at most the latest thirteen revisions of each focus and pause stream. The console merges those bounded samples by recorded instant, newest first. Exact time ties sort by activity kind and then descending revision. Older history outside the samples is not part of this view. The console omits actor and credential identities, historical reasons and payloads, job briefs, and private wake receipts.
