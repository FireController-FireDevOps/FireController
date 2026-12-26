# Permission reference

Generated from [the permission table](https://github.com/FireController-FireDevOps/FireController/blob/834ca91ef46808e1070ccba557b7a024baa538d7/internal/permissions/table.go). Regenerate with `go generate ./internal/permissions`.

The base level is the admission requirement. Any additional rule in the last column also applies in the circumstances it describes. An authenticated request may still require a bound worker, a valid resource selector or a supported transport. The [local API](local-api.md) and [remote MCP](remote-mcp.md) describe those contracts.

- **Public** requires no FireController project grant. Protocol-specific proof or transport authentication may still apply.
- **Read**, **write** and **manager** denote native project grants unless the row specifies a different boundary. Management includes read and write for that project.
- **Instance admin** applies to the instance operator, independently of any project-management grant.

## HTTP routes

These rows cover classified Client, Private and Public registrations, including optional routes. A methodless pattern delegates method admission to its protocol handler. The [route index](local-api.md) advertises only eligible client and public routes.

| Pattern | Classification | Base | Additional requirements |
| --- | --- | --- | --- |
| `/.well-known/oauth-authorization-server` | private | public | |
| `/.well-known/oauth-authorization-server/mcp` | private | public | |
| `/.well-known/oauth-protected-resource` | private | public | |
| `/.well-known/oauth-protected-resource/mcp` | private | public | |
| `/oauth/register` | private | public | Client registration is subject to the configured registration policy. |
| `/oauth/revoke` | private | public | OAuth client proof and revocable token as applicable. |
| `/oauth/token` | private | public | OAuth client, grant and PKCE or refresh proof as applicable. |
| `DELETE /api/v1/oauth/apps/{grant_id}` | private | read | Requires a current browser sign-in and management of every project granted to the app. |
| `DELETE /api/v1/operator/deployment-drain` | private | instance admin | |
| `DELETE /api/v1/projects/{project_id}` | private | manager | May act on an archived project. An exact receipt replay uses the credential and deleted project ID without a current project grant. |
| `DELETE /api/v1/projects/{project_id}/browser-session` | private | public | Expires cookies using session selection and origin rules. A current grant is not required. |
| `DELETE /api/v1/projects/{project_id}/credentials/{credential_id}` | private | manager | |
| `DELETE /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}` | client | write | |
| `DELETE /api/v1/projects/{project_id}/workers/{worker_id}/wake-location` | client | write | |
| `GET /api/v1` | client | read | A current credential suffices. No project grant is required. |
| `GET /api/v1/client-bundles` | client | read | A current credential suffices. No project grant is required. |
| `GET /api/v1/client-bundles/{platform}/{sha256}` | client | read | A current credential suffices. No project grant is required. |
| `GET /api/v1/instance` | client | read | A current credential suffices. No project grant is required. |
| `GET /api/v1/oauth/apps` | private | read | Requires a current browser sign-in. Lists apps that have at least one project the credential manages. |
| `GET /api/v1/oauth/authorization` | private | read | Requires a current browser sign-in for project or app data. OAuth error redirects may be returned without a sign-in. |
| `GET /api/v1/operator/deployment-drain` | private | instance admin | |
| `GET /api/v1/projects` | private | read | A native bearer lists its granted projects. Instance administrators can list all projects. |
| `GET /api/v1/projects/{project_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/backup-health` | client | read | |
| `GET /api/v1/projects/{project_id}/browser-session` | private | read | Requires the selected current browser session. |
| `GET /api/v1/projects/{project_id}/changes` | client | read | |
| `GET /api/v1/projects/{project_id}/conversations/{conversation_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/coordination/imports` | private | manager | |
| `GET /api/v1/projects/{project_id}/credentials` | private | manager | |
| `GET /api/v1/projects/{project_id}/delivery` | client | read | |
| `GET /api/v1/projects/{project_id}/health/computers` | client | read | |
| `GET /api/v1/projects/{project_id}/health/issues` | client | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `GET /api/v1/projects/{project_id}/health/issues/{issue_id}` | client | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `GET /api/v1/projects/{project_id}/health/phone-alerts` | client | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `GET /api/v1/projects/{project_id}/health/settings` | client | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `GET /api/v1/projects/{project_id}/history/collections/{collection_id}` | private | write | |
| `GET /api/v1/projects/{project_id}/history/collections/{collection_id}/pages` | private | write | |
| `GET /api/v1/projects/{project_id}/history/collections/{collection_id}/pages/{page_id}` | private | write | |
| `GET /api/v1/projects/{project_id}/inbox/{worker_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/inbox/{worker_id}/snapshot` | client | read | |
| `GET /api/v1/projects/{project_id}/inbox/{worker_id}/wake-digest` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist/history` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints/latest` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}/view` | private | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/log` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/progress/history` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/status` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/summary` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/updates` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/workstream` | client | read | |
| `GET /api/v1/projects/{project_id}/jobs/{job_id}/workstream/history` | client | read | |
| `GET /api/v1/projects/{project_id}/map/editorial` | client | read | |
| `GET /api/v1/projects/{project_id}/map/entries` | client | read | |
| `GET /api/v1/projects/{project_id}/map/entries/{entry_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/map/entries/{entry_id}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/map/entries/{entry_id}/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/map/imports/{source_key}` | private | manager | |
| `GET /api/v1/projects/{project_id}/map/imports/{source_key}/history` | private | manager | |
| `GET /api/v1/projects/{project_id}/map/imports/{source_key}/history/{revision}` | private | manager | |
| `GET /api/v1/projects/{project_id}/map/overview` | client | read | |
| `GET /api/v1/projects/{project_id}/message-events` | client | read | |
| `GET /api/v1/projects/{project_id}/message-events/stream` | client | read | A host query parameter requires a native project-management bearer. |
| `GET /api/v1/projects/{project_id}/messages/{message_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/messages/{message_id}/delivery` | client | read | |
| `GET /api/v1/projects/{project_id}/my-questions` | private | read | |
| `GET /api/v1/projects/{project_id}/notes` | client | read | |
| `GET /api/v1/projects/{project_id}/notes/{note_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/notes/{note_id}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/notes/{note_id}/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/outbox/{worker_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/page-picture` | client | read | |
| `GET /api/v1/projects/{project_id}/page-questions` | client | read | |
| `GET /api/v1/projects/{project_id}/people` | client | read | |
| `GET /api/v1/projects/{project_id}/presentation` | client | read | |
| `GET /api/v1/projects/{project_id}/presentation/history` | client | read | |
| `GET /api/v1/projects/{project_id}/presentation/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/project-events/stream` | client | read | |
| `GET /api/v1/projects/{project_id}/publication` | private | manager | |
| `GET /api/v1/projects/{project_id}/question-devices` | private | read | |
| `GET /api/v1/projects/{project_id}/reviews/activity` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/adoption-obligations` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/adoption-obligations/{id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/attempts/{attempt_id}/unread-comments` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/deferred` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/adjudication` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/policy` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/execution/configuration` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/lanes/{channel}/decisions` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/lanes/{channel}/diagnostics` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/next` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/operations` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/operations/{operation_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/operations/{operation_id}/status` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/policy` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/publications/{publication_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{number}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{number}/attempts` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{number}/hosted-attempt/{attempt_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{number}/runs` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{pull_number}/following` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/pulls/{pull_number}/scheduling` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/queue` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/queue-priority` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/queue-sorting` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/queue/active` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/record-holds` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/rounds/progress` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/rounds/{pull_number}/{channel}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/routed-findings` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/routes` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/routes/{route_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/runs/{run_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/scheduling` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/selections/{selection_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/source-refreshes/{refresh_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/source/{pull_number}/ci` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/source/{pull_number}/policy` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/source/{pull_number}/readiness` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/subagent-reports/{run_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/reviews/watch` | client | read | |
| `GET /api/v1/projects/{project_id}/roles` | client | read | |
| `GET /api/v1/projects/{project_id}/roles/{role}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/search` | client | read | |
| `GET /api/v1/projects/{project_id}/settings` | client | read | |
| `GET /api/v1/projects/{project_id}/settings/{key}` | client | read | |
| `GET /api/v1/projects/{project_id}/settings/{key}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/items` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/items/{key}` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/items/{key}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/items/{key}/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/milestones` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/milestones/{key}` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/milestones/{key}/history` | client | read | |
| `GET /api/v1/projects/{project_id}/tracking/milestones/{key}/history/{revision}` | client | read | |
| `GET /api/v1/projects/{project_id}/wake/attention` | client | manager | Native bearer only. |
| `GET /api/v1/projects/{project_id}/wake/backlog` | client | manager | Native bearer only. |
| `GET /api/v1/projects/{project_id}/wake/claims/{worker_id}` | client | manager | Native bearer only. |
| `GET /api/v1/projects/{project_id}/wake/commands` | client | manager | Native bearer only. |
| `GET /api/v1/projects/{project_id}/wake/launches/next` | private | manager | Native bearer only. |
| `GET /api/v1/projects/{project_id}/wake/report` | client | read | |
| `GET /api/v1/projects/{project_id}/watched-branches` | client | read | |
| `GET /api/v1/projects/{project_id}/work-style` | client | read | |
| `GET /api/v1/projects/{project_id}/worker-inboxes` | client | read | |
| `GET /api/v1/projects/{project_id}/workers` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/presence` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/pause` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/pause/history` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job/history` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/retirement` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/role-brief` | client | read | |
| `GET /api/v1/projects/{project_id}/workers/{worker_id}/wake-location` | client | read | |
| `GET /api/v1/public/project-locations/{address}` | public | public | |
| `GET /api/v1/public/projects/{slug}` | public | public | |
| `GET /api/v1/public/projects/{slug}/events` | public | public | |
| `GET /api/v1/public/projects/{slug}/history` | public | public | |
| `GET /api/v1/public/projects/{slug}/history/{revision}` | public | public | |
| `GET /api/v1/public/projects/{slug}/view` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/changes` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/jobs` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/map/overview` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/reviews/pulls/{number}` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/reviews/pulls/{number}/runs` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/reviews/queue` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/reviews/rounds/progress` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/reviews/runs/{run_id}` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/roles` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/workers` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `GET /api/v1/public/projects/{slug}/view/workers/{worker_id}` | public | public | Only for a published project, and only while its switch under What visitors can look at is on. |
| `PATCH /api/v1/projects/{project_id}/jobs/{job_id}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/jobs/{job_id}/checklist/items/{item_id}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/jobs/{job_id}/questions/{question_id}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/map/entries/{entry_id}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/notes/{note_id}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/tracking/items/{key}` | client | write | |
| `PATCH /api/v1/projects/{project_id}/tracking/milestones/{key}` | client | write | |
| `POST /api/v1/browser-session/adopt` | private | read | Requires a browser-wide sign-in and read access to the selected project. |
| `POST /api/v1/hooks/github` | private | public | Requires the configured GitHub webhook signature. |
| `POST /api/v1/oauth/authorization` | private | read | A current browser sign-in can decline. Approval also requires management for each selected project. OAuth error redirects may be returned without a sign-in. |
| `POST /api/v1/operator/browser-credentials` | private | instance admin | |
| `POST /api/v1/operator/connector-credentials` | private | instance admin | |
| `POST /api/v1/operator/deployment-drain` | private | instance admin | |
| `POST /api/v1/projects` | private | manager | A native non-connector bearer must manage an active project, or hold instance administration. |
| `POST /api/v1/projects/{project_id}/archive` | private | manager | May act on an archived project. |
| `POST /api/v1/projects/{project_id}/browser-session` | private | read | Requires a non-connector bearer and the expected instance. |
| `POST /api/v1/projects/{project_id}/browser-session/adopt` | private | read | Requires a browser-wide sign-in and read access to the selected project. |
| `POST /api/v1/projects/{project_id}/browser-session/renew` | private | read | Requires the selected current browser session and same-origin request. |
| `POST /api/v1/projects/{project_id}/browser-session/switch` | private | read | Requires the current browser session, same-origin request and access to the selected project. |
| `POST /api/v1/projects/{project_id}/coordination/imports/apply` | private | manager | |
| `POST /api/v1/projects/{project_id}/coordination/imports/preview` | private | manager | |
| `POST /api/v1/projects/{project_id}/credentials` | private | manager | |
| `POST /api/v1/projects/{project_id}/credentials/{credential_id}` | private | manager | |
| `POST /api/v1/projects/{project_id}/health/issues/{issue_id}/resolve` | client | write | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `POST /api/v1/projects/{project_id}/health/test-push` | private | write | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `POST /api/v1/projects/{project_id}/history/collections` | private | write | |
| `POST /api/v1/projects/{project_id}/history/collections/{collection_id}/cancel` | private | write | |
| `POST /api/v1/projects/{project_id}/history/collections/{collection_id}/resume` | private | write | |
| `POST /api/v1/projects/{project_id}/jobs` | client | write | |
| `POST /api/v1/projects/{project_id}/jobs/{job_id}/files` | client | write | |
| `POST /api/v1/projects/{project_id}/jobs/{job_id}/questions` | client | write | |
| `POST /api/v1/projects/{project_id}/map/entries` | client | write | |
| `POST /api/v1/projects/{project_id}/map/import` | private | manager | |
| `POST /api/v1/projects/{project_id}/map/import/preview` | private | manager | |
| `POST /api/v1/projects/{project_id}/messages` | client | write | |
| `POST /api/v1/projects/{project_id}/messages/ack` | client | write | |
| `POST /api/v1/projects/{project_id}/messages/seen` | client | write | |
| `POST /api/v1/projects/{project_id}/messages/{message_id}/ack` | client | write | |
| `POST /api/v1/projects/{project_id}/messages/{message_id}/seen` | client | write | |
| `POST /api/v1/projects/{project_id}/my-profile` | private | write | |
| `POST /api/v1/projects/{project_id}/my-questions/{question_id}/answers` | private | write | |
| `POST /api/v1/projects/{project_id}/notes` | client | write | |
| `POST /api/v1/projects/{project_id}/page-questions` | client | write | |
| `POST /api/v1/projects/{project_id}/page-questions/read` | private | write | |
| `POST /api/v1/projects/{project_id}/publication/preview` | private | manager | |
| `POST /api/v1/projects/{project_id}/publication/unpublish` | private | manager | |
| `POST /api/v1/projects/{project_id}/question-devices` | private | write | |
| `POST /api/v1/projects/{project_id}/question-devices/{device_id}/remove` | private | write | |
| `POST /api/v1/projects/{project_id}/repository` | private | manager | May act on an archived project. |
| `POST /api/v1/projects/{project_id}/restore` | private | manager | May act on an archived project. |
| `POST /api/v1/projects/{project_id}/reviews/actions-job-log/observe` | client | read | |
| `POST /api/v1/projects/{project_id}/reviews/actions-liveness/observe` | client | read | |
| `POST /api/v1/projects/{project_id}/reviews/actions-run/observe` | client | read | |
| `POST /api/v1/projects/{project_id}/reviews/adoption-obligations/apply` | private | write | |
| `POST /api/v1/projects/{project_id}/reviews/adoption-obligations/preview` | private | write | |
| `POST /api/v1/projects/{project_id}/reviews/adoption-obligations/{id}/resolve` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/adoption-obligations/{id}/retarget` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/attempts/{attempt_id}/retained-recovery` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/attempts/{attempt_id}/settlement` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/attempts/{attempt_id}/unread-release` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/ci-passes` | client | write | Only the worker that holds the project's coordinator role. |
| `POST /api/v1/projects/{project_id}/reviews/ci/named-watch` | client | write | Requires the current unpaused static worker connector; no OAuth or browser credentials. |
| `POST /api/v1/projects/{project_id}/reviews/ci/watch` | client | read | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/corrections` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/decisions` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/decisions/batch` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/finalization` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/fixes` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/fixes/batch` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/operational-fixes` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/evidence/{evidence_id}/routes` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/execution/configuration` | client | write | Establishing or changing a capability binding requires instance administration. For an installed capability marked manager-selectable, project management can authorize a new binding. |
| `POST /api/v1/projects/{project_id}/reviews/execution/queue/add` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/execution/queue/move` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/execution/queue/remove` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/execution/queue/reorder` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/execution/queue/restore` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/external-hosted/{pull_number}/settlement` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/import/apply` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/import/preview` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/observations` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/operations/{operation_id}/control` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/publications` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/publications/{publication_id}/recovery` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/pulls/{pull_number}/merge` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/pulls/{pull_number}/scheduling` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/queue-priority` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/queue/edits` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/record-holds/fix` | client | write | Only the worker that holds the project's coordinator role, or someone who manages the project. |
| `POST /api/v1/projects/{project_id}/reviews/requests` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/rounds/adoption/apply` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/rounds/adoption/preview` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/rounds/{pull_number}/{channel}` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/route-entries` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/routes/{route_id}/decisions` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/routes/{route_id}/fixes` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/selections` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/source-refreshes` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/subagent-reports` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/subagent-reports/{run_id}/updates` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/transfer/apply` | client | write | |
| `POST /api/v1/projects/{project_id}/reviews/transfer/preview` | client | write | |
| `POST /api/v1/projects/{project_id}/tracking/batch` | client | write | |
| `POST /api/v1/projects/{project_id}/tracking/items/{key}/links` | client | write | |
| `POST /api/v1/projects/{project_id}/wake/commands/{blocker_id}/ended` | client | manager | Native bearer only. |
| `POST /api/v1/projects/{project_id}/wake/computer` | private | manager | Native bearer only. |
| `POST /api/v1/projects/{project_id}/wake/launches/{launch_id}/claim` | private | manager | Native bearer only. |
| `POST /api/v1/projects/{project_id}/wake/launches/{launch_id}/claim-existing` | private | manager | Native bearer only; exact existing active assignment. |
| `POST /api/v1/projects/{project_id}/wake/launches/{launch_id}/claim-verified` | private | manager | Native bearer only. |
| `POST /api/v1/projects/{project_id}/wake/launches/{launch_id}/finish` | private | manager | Native bearer only. |
| `POST /api/v1/projects/{project_id}/wake/launches/{launch_id}/register-wake` | private | manager | Native bearer only; exact fresh launch claim. |
| `POST /api/v1/projects/{project_id}/workers` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/launches/{launch_id}/startup-receipt` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/spawn` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/{worker_id}/rename` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/{worker_id}/restore` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/{worker_id}/retire` | client | write | |
| `POST /api/v1/projects/{project_id}/workers/{worker_id}/wake-location/missing` | client | write | |
| `PUT /api/v1/oauth/apps/{grant_id}/projects/{project_id}/workers` | private | read | Requires a current browser sign-in and management of the selected project. |
| `PUT /api/v1/projects/{project_id}/credentials/{credential_id}` | private | manager | |
| `PUT /api/v1/projects/{project_id}/credentials/{credential_id}/label` | private | manager | |
| `PUT /api/v1/projects/{project_id}/credentials/{credential_id}/workers` | private | manager | |
| `PUT /api/v1/projects/{project_id}/jobs/{job_id}/checklist` | client | write | |
| `PUT /api/v1/projects/{project_id}/jobs/{job_id}/summary` | client | write | |
| `PUT /api/v1/projects/{project_id}/jobs/{job_id}/visitors` | private | manager | |
| `PUT /api/v1/projects/{project_id}/jobs/{job_id}/workstream` | client | write | |
| `PUT /api/v1/projects/{project_id}/map/entries/{entry_id}` | client | write | |
| `PUT /api/v1/projects/{project_id}/presentation` | private | manager | |
| `PUT /api/v1/projects/{project_id}/publication` | private | manager | |
| `PUT /api/v1/projects/{project_id}/reviews/pulls/{pull_number}/following` | client | write | |
| `PUT /api/v1/projects/{project_id}/roles/{role}` | client | write | |
| `PUT /api/v1/projects/{project_id}/settings/{key}` | private | write | An instance-scope write requires instance administration, or management of the operations home project when acting in it, in the mutation and during receipt replay. Only an instance administrator can change the operations home itself. |
| `PUT /api/v1/projects/{project_id}/tracking/items/{key}` | client | write | |
| `PUT /api/v1/projects/{project_id}/tracking/milestones/{key}` | client | write | |
| `PUT /api/v1/projects/{project_id}/work-style` | private | manager | |
| `PUT /api/v1/projects/{project_id}/workers/{worker_id}/health-issues/{kind}` | client | write | |
| `PUT /api/v1/projects/{project_id}/workers/{worker_id}/pause` | client | write | |
| `PUT /api/v1/projects/{project_id}/workers/{worker_id}/primary-job` | client | write | |
| `PUT /api/v1/projects/{project_id}/workers/{worker_id}/role-brief` | client | write | |
| `PUT /api/v1/projects/{project_id}/workers/{worker_id}/wake-location` | client | write | |

## MCP tools

Tools that call the service inherit native authorization. The MCP read-only annotation describes side effects. A read-only preview may still require write or manager access.

| Tool | Base | Additional requirements |
| --- | --- | --- |
| `actions_job_log_read` | read | |
| `actions_liveness_read` | read | |
| `actions_run_read` | read | |
| `backup_health_read` | read | |
| `batch` | public | Each selected tool enforces its own requirement, including argument-dependent checks. |
| `connector_projects` | read | Only available on remote connectors with multiple project or worker choices. Lists current bindings. |
| `context` | public | Stdio inspects local configuration. Remote transport requires an active connector. |
| `coordination_import_apply` | manager | |
| `coordination_import_preview` | manager | |
| `coordination_import_read` | manager | |
| `doctor` | read | |
| `fleet_wake_report` | read | |
| `health_computers_list` | read | |
| `health_issue_read` | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `health_issue_report` | write | |
| `health_issue_resolve` | write | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `health_issues_list` | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `health_phone_alerts_list` | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `health_settings_read` | read | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `health_stuck_work_list` | read | |
| `health_test_push` | write | Requires instance administration or management of the operations home project (from any project), or a configured operator worker in the operations home project. |
| `history_collection_cancel` | write | |
| `history_collection_capture_read` | write | |
| `history_collection_enqueue` | write | |
| `history_collection_pages` | write | |
| `history_collection_read` | write | |
| `history_collection_resume` | write | |
| `inbox_ack` | write | |
| `inbox_ack_batch` | write | |
| `inbox_delivery_read` | read | |
| `inbox_events` | read | |
| `inbox_list` | read | |
| `inbox_message_read` | read | |
| `inbox_seen` | write | |
| `inbox_seen_batch` | write | |
| `inbox_send` | write | |
| `inbox_snapshot` | read | |
| `inbox_thread` | read | |
| `item_links_change` | write | |
| `item_list` | read | |
| `item_read` | read | |
| `item_update` | write | |
| `item_upsert` | write | |
| `job_changes_list` | read | |
| `job_checklist_history` | read | |
| `job_checklist_item_update` | write | |
| `job_checklist_read` | read | |
| `job_checklist_replace` | write | |
| `job_file_add` | write | |
| `job_file_read` | read | |
| `job_file_remove` | write | |
| `job_history` | read | |
| `job_log_read` | read | |
| `job_primary_history` | read | |
| `job_primary_read` | read | |
| `job_primary_replace` | write | |
| `job_progress_history` | read | |
| `job_question_ask` | write | |
| `job_question_update` | write | |
| `job_read` | read | |
| `job_revision_read` | read | |
| `job_status_read` | read | |
| `job_summary_read` | read | |
| `job_summary_set` | write | |
| `job_update` | write | |
| `job_workstream_history` | read | |
| `job_workstream_read` | read | |
| `job_workstream_replace` | write | |
| `jobs_assigned` | read | |
| `jobs_create` | write | |
| `jobs_list` | read | |
| `map_entry_create` | write | |
| `map_entry_history` | read | |
| `map_entry_list` | read | |
| `map_entry_read` | read | |
| `map_entry_replace` | write | |
| `map_entry_revision_read` | read | |
| `map_entry_update` | write | |
| `map_import_apply` | manager | |
| `map_import_history` | manager | |
| `map_import_preview` | manager | |
| `map_import_read` | manager | |
| `map_import_revision_read` | manager | |
| `map_overview_read` | read | |
| `milestone_list` | read | |
| `milestone_read` | read | |
| `milestone_update` | write | |
| `milestone_upsert` | write | |
| `note_create` | write | |
| `note_history` | read | |
| `note_list` | read | |
| `note_read` | read | |
| `note_revision_read` | read | |
| `note_update` | write | |
| `outbox_list` | read | |
| `page_picture` | read | |
| `people_list` | read | |
| `presentation_history` | read | |
| `presentation_read` | read | |
| `presentation_replace` | manager | |
| `presentation_revision_read` | read | |
| `project_archive` | manager | May act on an archived project. |
| `project_create` | manager | A native non-connector bearer must manage an active project, or hold instance administration. |
| `project_credential_add` | manager | |
| `project_credential_grant` | manager | |
| `project_credential_label` | manager | |
| `project_credential_revoke` | manager | |
| `project_credential_update` | manager | |
| `project_credentials_list` | manager | |
| `project_delete` | manager | May act on an archived project. An exact receipt replay uses the credential and deleted project ID without a current project grant. |
| `project_list` | read | A native bearer lists its granted projects. Instance administrators can list all projects. |
| `project_repository_set` | manager | May act on an archived project. |
| `project_restore` | manager | May act on an archived project. |
| `project_role_history` | read | |
| `project_role_set` | write | |
| `project_roles_list` | read | |
| `project_search` | read | |
| `project_watched_branches_read` | read | |
| `publication_apply` | manager | |
| `publication_configuration_read` | manager | |
| `publication_prepare` | manager | |
| `publication_preview` | manager | |
| `publication_unpublish` | manager | |
| `review_activity_read` | read | |
| `review_adjudication_read` | read | |
| `review_attempt_settle` | write | |
| `review_attempts` | read | |
| `review_checkpoint_publish` | write | |
| `review_checkpoint_read` | read | |
| `review_checkpoint_recover` | write | |
| `review_ci_pass` | write | Only the worker that holds the project's coordinator role. |
| `review_deferred_list` | read | |
| `review_evidence_read` | read | |
| `review_execution_configure` | write | Establishing or changing a capability binding requires instance administration. For an installed capability marked manager-selectable, project management can authorize a new binding. |
| `review_execution_read` | read | |
| `review_external_hosted_settle` | write | |
| `review_finding_correct_fix` | write | |
| `review_finding_decide` | write | |
| `review_finding_fix` | write | |
| `review_finding_operational_fix` | write | |
| `review_finding_route` | write | |
| `review_findings_decide` | write | |
| `review_findings_fix` | write | |
| `review_following_read` | read | |
| `review_following_update` | write | |
| `review_hosted_recover` | write | |
| `review_hosted_release` | write | |
| `review_hosted_unread_read` | read | |
| `review_import_apply` | write | |
| `review_import_preview` | write | |
| `review_lane_diagnostic` | read | |
| `review_next_read` | read | |
| `review_obligation_read` | read | |
| `review_obligation_resolve` | write | |
| `review_obligation_retarget` | write | |
| `review_obligations_import_apply` | write | |
| `review_obligations_import_preview` | write | |
| `review_obligations_list` | read | |
| `review_operation_control` | write | |
| `review_operation_read` | read | |
| `review_operations_list` | read | |
| `review_policy_assess` | read | |
| `review_policy_read` | read | |
| `review_progress_read` | read | |
| `review_pull` | read | |
| `review_pull_scheduling_read` | read | |
| `review_pull_scheduling_update` | write | |
| `review_queue` | read | |
| `review_queue_add` | write | |
| `review_queue_edit` | write | |
| `review_queue_move` | write | |
| `review_queue_priority_read` | read | |
| `review_queue_priority_set` | write | |
| `review_queue_remove` | write | |
| `review_queue_reorder` | write | |
| `review_queue_restore` | write | |
| `review_record_fix` | write | Only the worker that holds the project's coordinator role, or someone who manages the project. |
| `review_record_holds` | read | |
| `review_request` | write | |
| `review_round_adoption_apply` | write | |
| `review_round_adoption_preview` | write | |
| `review_rounds_configure` | write | |
| `review_rounds_read` | read | |
| `review_route_create` | write | |
| `review_route_decide` | write | |
| `review_route_fix` | write | |
| `review_route_read` | read | |
| `review_routes_list` | read | |
| `review_run` | read | |
| `review_runs` | read | |
| `review_scheduling_read` | read | |
| `review_selection_decision_history` | read | |
| `review_selection_read` | read | |
| `review_source_ci_assess` | read | |
| `review_source_finalize` | write | |
| `review_source_policy_assess` | read | |
| `review_source_readiness` | read | |
| `review_source_refresh` | write | |
| `review_source_refresh_read` | read | |
| `review_start` | write | |
| `review_subagent_read` | read | |
| `review_subagent_record` | write | |
| `review_subagent_update` | write | |
| `review_transfer_apply` | write | |
| `review_transfer_preview` | write | |
| `setting_history` | read | |
| `setting_list` | read | |
| `setting_read` | read | |
| `setting_reset` | write | An instance-scope write requires instance administration, or management of the operations home project when acting in it, in the mutation and during receipt replay. Only an instance administrator can change the operations home itself. |
| `setting_set` | write | An instance-scope write requires instance administration, or management of the operations home project when acting in it, in the mutation and during receipt replay. Only an instance administrator can change the operations home itself. |
| `tracking_batch` | write | |
| `tracking_history` | read | |
| `tracking_revision_read` | read | |
| `wait_for_ci` | read | |
| `wait_for_messages` | read | |
| `wait_for_reviews` | read | |
| `work_style_read` | read | |
| `work_style_set` | manager | |
| `worker_create` | write | |
| `worker_inboxes_list` | read | |
| `worker_pause_history` | read | |
| `worker_pause_read` | read | |
| `worker_pause_replace` | write | |
| `worker_rename` | write | |
| `worker_restore` | write | |
| `worker_retire` | write | |
| `worker_retirement_read` | read | |
| `worker_role_read` | read | |
| `worker_role_replace` | write | |
| `worker_spawn` | write | |
| `worker_startup_receipt` | write | |
| `worker_wake_location_claim` | write | |
| `worker_wake_location_clear` | write | |
| `worker_wake_location_read` | read | |
| `workers_list` | read | |
