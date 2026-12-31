# Design and delivery

Start with the [project overview](https://github.com/FireController-FireDevOps/FireController/blob/58815b6f9a12b0e6628cb0798a23aff8533d6a61/README.md). For the user’s decisions, see the [behaviour register](behaviour-register.md).

## Start here

- [Product scope](product.md) — What the service does.
- [Onboarding](onboarding.md) and the [onboarding skill](https://github.com/FireController-FireDevOps/FireController/blob/58815b6f9a12b0e6628cb0798a23aff8533d6a61/skills/firecontroller-onboard/SKILL.md) — Set up a project.
- [Ways of working](work-styles.md) — Choose how people and agents work together.
- [Shared project experience](shared-project-experience.md) — Use one address for public and private views.
- [Browser guide](browser-guide.md) — Find your way around the website.
- [Development](development.md) — Build, test and work on a stack.
- [Behaviour register](behaviour-register.md) — Look up the user’s decisions and the tests that protect them.
- [Design decisions](decisions.md) — Find the reasons behind technical choices.
- [Architecture](architecture.md) — Trace service boundaries, storage and access.
- [Delivery plan](delivery.md) — Check what has shipped and what remains.

## Workers and agents

- [Everyday-use skill](../../SKILL.md) — Work with jobs, messages and handoffs.
- [Skills plugin](plugin.md) — Install and update the skills.
- [Agent and client contract](agent-client.md) — Use profiles, commands, subscriptions and retries.
- [AI usability](ai-usability.md) — Keep agent reads and updates small.
- [Local MCP tools](mcp.md) — Connect a local client.
- [Remote MCP](remote-mcp.md) — Connect a remote client.
- [Local API](local-api.md) — Look up HTTP routes.
- [Permission reference](permissions.md) — Check who can do what.
- [Project management](local-api.md) and [actors](architecture.md#projects-and-actors) — Grant project access and manage credentials.
- [Project roles](project-roles.md) — Assign responsibilities to workers.
- [Worker role brief](worker-role.md) — Set standing instructions.
- [Worker contact](worker-presence.md) — See when a worker last used FireController.
- [Worker primary job](worker-focus.md) — Choose which job to resume.
- [Worker pause state](worker-pause.md) — Pause and resume a worker.
- [Worker wake-ups](worker-wake.md) — Connect chats and receive notifications.
- [Worker retirement](worker-retirement.md) — Retire a worker and hand over messages.
- [Project lifecycle](project-lifecycle.md) — Create, archive, restore or delete a project.

## Jobs and messages

- [Job state](job-state.md) — Track progress and blockers.
- [Job checklists](job-progress.md) — Plan steps and revise them safely.
- [Job summaries](job-summaries.md) — Write and publish a summary.
- [A job's history](job-history.md) — Read events in order.
- [How a job finishes](job-finish.md) — Record a result or drop a job.
- [Job questions](job-questions.md) — Ask a person and track the answer.
- [Pictures and pages on a job](job-files.md) — Attach a picture or point to a page.
- [Deferred notes](notes.md) — Keep reminders and sources.
- [Quiet agent message wait](message-wait.md) — Wait for incoming messages.
- [Incoming message events](message-events.md) — Resume a message stream.
- [Project search](search.md) — Find past work and decisions.

## Website and Project

- [Delivery and Project website](browser-experience.md) — See delivery status and project direction.
- [Browser coordination views](browser-coordination.md) — Work with jobs, inboxes and workers.
- [Public project website](public-site.md) — Choose what visitors see.
- [Project presentation and metadata](project-presentation.md) — Set the project name, colours and links.
- [Project map](project-map.md) — Describe workstreams and milestones.
- [Browser session renewal](browser-session-renewal.md) — Stay signed in.
- [Demo website](demo.md) — Explore a site with sample data.
- [Page pictures](page-pictures.md) — See a page as a read-only user.
- [Messages from a page](page-questions.md) — Contact the worker responsible for a page.

## Review queue and CI

- [Review skill](../../../firecontroller-reviews/SKILL.md) — Review a PR and decide findings.
- [Review health check skill](https://github.com/FireController-FireDevOps/FireController/blob/58815b6f9a12b0e6628cb0798a23aff8533d6a61/skills/firecontroller-review-health-check/SKILL.md) — Check whether more reviews are useful.
- [Review orchestration](reviews.md) — Understand review rules.
- [Native review workspace](review-workspace.md) — Manage the PR queue.
- [Next reviews](next-reviews.md) — See what runs next.
- [Review scheduling](review-scheduling.md) — Choose the next available review slot.
- [Per-PR review rounds](review-round-controls.md) — Set review limits and stopping rules.
- [PR inbox notifications](review-notifications.md) — Follow a PR.
- [Automatic GitHub observation](github-observation.md) — Track branches and pull requests.
- [Project review activity](review-activity.md) — Check hourly activity.
- [Observed review readiness](review-readiness.md) — Read the latest readiness checks.
- [Required CI observations](review-ci.md) — Identify required checks.
- [Waiting for CI](ci-wait.md) — Wait for one head and base.
- [Subagent reviews](subagent-reviews.md) — Record independent reviews.
- [Native review evidence controls](review-controls.md) — Read findings and record decisions.
- [Same-project finding routes](review-routes.md) — Send findings to another PR.
- [Public review checkpoints](review-publication.md) — Publish review progress.

## Review execution and history

- [Native review execution](review-execution.md) — Follow a review from request to result.
- [Operation discovery](review-operations.md) — Recover an operation without its ID.
- [Ended review settlement](hosted-settlement.md) — Settle a review that ended outside FireController.
- [Provider observations](provider-observations.md) — Interpret provider results.
- [Source refresh and observed policy](review-source.md) — Refresh a PR and check its policy.
- [Source preparation retries](source-preparation-retry-design.md) — Retry a failed source check.
- [Retained review history](review-history-growth.md) — Read older rounds without loading the full history.
- [Review replay](review-replay.md) — Check saved reviews against a new parser.
- [Prepared review import](review-import.md) — Preview and import reviews.
- [Legacy adoption](legacy-adoption.md) — Carry over earlier review rules.
- [Unfinished adoption obligations](adoption-obligations.md) — Finish work left by an import.

## Releases and operations

- [Build publication and deployment](releases.md) — Publish builds and deploy a tested commit.
- [Client updates](client-updates.md) — Keep installed tools current.
- [Hosting and HTTPS](hosting.md) — Run the service and configure HTTPS.
- [Container runtime](container-runtime.md) — Run the container.
- [Operator settings](settings.md) and [operator choices](design/operations/settings.md) — Choose instance and project settings.
- [Instance health](instance-health.md) — Diagnose service problems.
- [Computer health](computer-health.md) — Check memory, disk and usage.
- [Alerts and who gets them](alerts.md) — Route alerts.
- [Database retention](database-retention.md) — Understand what the service keeps.
- [Managed backups](backups.md) — Schedule copies and test restores.
- [Offsite backups](offsite-backups.md) — Send copies to remote storage.
- [Restoring an old backup](restore-old-backup.md) — Restore an earlier backup and upgrade it.
- [Rebuilding after a lost server](rebuild-lost-server.md) — Recover from a lost server.
- [Provider resumption](provider-resumption.md) — Resume provider work after a restore.

## Evidence and checks

- [Acceptance and performance](acceptance.md) — Check release requirements and performance.
- [Inherited evidence](inherited-evidence.md) — Trace the original evidence.
- [Source-pass adjudication](source-review.md) — Check coverage against the source.
- [Proof records](records) — Read earlier test results.

Public documentation must not contain live messages, private job briefs, credentials, installed user paths, or provider captures. Historical code references use the pinned public source snapshot.
