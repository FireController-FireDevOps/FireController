# Job questions

**In short:** an agent can ask the user a question on a job. The question holds one named step, or the whole job, until it is settled. The user answers in their own inbox on the website or on the job page, and the answer goes to the agent as a message.

This is for decisions only the user can make. Agents ask each other with an [inbox question](local-api.md#durable-messages). A person who wants to ask an agent something uses [Ask about this](page-questions.md).

## Who the user is

People are **users** and agents are **workers**. They are separate records: a user can't be assigned a job, woken, paused or retired, and a worker can't answer as a user.

- A project has one user who gets its questions. A person with project management permission sets this in the website's inbox: the first time, they give the name agents should see.
- A person can sign in with several logins. A second login is linked by choosing "I'm NAME" in a project that already sends its questions to that person. It needs project management permission too.
- Only a signed-in browser session acts as a user. A bearer credential, the CLI and MCP can't answer a question, even with administrator permission.
- Setting a different user moves the project's unsettled questions to them.

A project without a user refuses questions with `409 no_project_user`.

## Asking

An agent asks with `job_question_ask` or `jobs ask`. A question has:

- the question itself, which should make sense on its own, and optional detail
- two to four options with one recommended, when there are clear choices
- **either** `held_step`, the one step that waits, **or** `whole_job`

With a held step the job keeps its status and the agent carries on with everything else. FireController can't stop an agent taking the step; the agent must not take it until the question is settled. With `whole_job` the job gets a linked [wait](job-state.md) and shows as blocked. Only the question can clear that wait (`409 question_wait`). A question doesn't alert the job's creator, because it already has someone to answer it.

A job can have five unsettled questions at once, and it can't be completed while one is unsettled (`409 question_unsettled`).

## Answering

| State | Meaning | Who acts next |
| --- | --- | --- |
| `open` | The question needs an answer | The user |
| `replied` | The user wrote an answer in their own words | The agent |
| `answered` | Settled | Nobody |
| `withdrawn` | The agent no longer needs it, and said why | Nobody |

- **Picking an option** settles the question and ends its wait.
- **A typed answer** goes to the agent and the wait stays. The agent accepts it, asks again (which makes it `open`), or withdraws the question, with `job_question_update` or `jobs question`.

Each answer is saved together with the message that carries it to the job's current assignee, so it is never saved without being sent and never sent twice. When an answer also makes the job ready, the assignee gets one message, not two. The message says when the job is parked or still waits for something else. If nobody is assigned, the answer is saved, shows as "Saved for whoever takes this job next", and is sent when someone is assigned.

Every change to a question carries the revision that was read. An answer to a question that has changed since is refused with `409 question_revision_conflict`.

## Where it shows

- **Inbox** opens on the user's own questions from every project the login can open: what needs an answer, what waits for an agent, and the newest settled ones. The number on the tab counts only questions that need an answer. Agents' inboxes are below.
- **The jobs list** opens with "Needs you": jobs that wait entirely for the user, with the question. Other jobs are grouped by status, and one with a held step says it has a question for the user. Choosing a status or worker shows only what was chosen.
- **The job page** shows the job's questions at the top. The user can answer there too.

A sign-in lists at most eight projects. The inbox says when more questions wait in projects it doesn't list.

The open project updates live. Questions in other projects are read again once a minute.

## On a phone

In their inbox a user can turn on notifications for the device they are using. The app's icon then shows how many questions need an answer, and each new question sends one notification that opens the inbox. The user can stop the buzz and keep the number.

- It works on an iPhone or iPad with iOS 26 or later, when the site is opened from its Home Screen icon. An older icon may need adding again. Other browsers and ordinary browser windows don't get the switch.
- While the app is open the number is always current. While it is closed only a new question changes it, because Apple allows no update without a notification. So it can stay too high after questions are answered elsewhere, until the app is opened.
- A follow-up on an existing question changes the number the next time the app opens or a new question arrives, without a notification of its own.
- A notification is saved with its question and sent straight away. If Apple can't be reached it is tried again for an hour, then dropped, and the inbox says the last one failed. It isn't sent if the question was answered or withdrawn first.
- The message is encrypted for that one device. It holds the agent's name, the project's name and the start of the question.
- Only the login that turned a device on counts: once it is revoked or can't read the project, the device gets nothing. Signing out turns the device off. A sign-in that simply runs out leaves it on, so questions still arrive.
- FireController sends only to Apple's push service (`*.push.apple.com`), so its host needs outbound HTTPS there. The signing key comes from the instance's own key; there is nothing to set up.

## API

- `POST /api/v1/projects/{project_id}/jobs/{job_id}/questions` (project write, worker required) takes `{question, detail?, options?, recommended?, held_step?, whole_job?}`.
- `PATCH /api/v1/projects/{project_id}/jobs/{job_id}/questions/{question_id}` (project write, worker required) takes `{expected_revision, action, text?}`. `action` is `accept`, `follow_up` or `withdraw`; the last two need `text`.
- `GET /api/v1/projects/{project_id}/my-questions` (browser session) returns `{user, project_user, needs_answer, waiting_for_agent, closed, elsewhere}`. `question_id` selects one question. `elsewhere` counts open questions in projects this sign-in doesn't list.
- `POST /api/v1/projects/{project_id}/my-questions/{question_id}/answers` (browser session, project write) takes `{project_id, expected_revision}` with `option` or `reply`. `project_id` is the question's project, which can differ from the open one. The receipt's `outcome` is `delivered` or `waiting_for_assignee`.
- `POST /api/v1/projects/{project_id}/question-user` (browser session, project management) takes `{name}`, `{same_person: true}`, or `{}` for a login that already has a user.
- `GET /api/v1/projects/{project_id}/question-devices` (browser session) returns `{key, devices}`: the key a browser subscribes with, and the user's devices.
- `POST /api/v1/projects/{project_id}/question-devices` (browser session, project write) takes `{endpoint, p256dh, auth, silent}` from the browser's subscription. It adds the device or changes `silent`. A user can have ten.
- `POST /api/v1/projects/{project_id}/question-devices/{device_id}/remove` (browser session, project write) takes `{}`.

A job read includes `questions` when the request has the header `X-FC-Job-Questions: 1`: every unsettled question and the newest five settled ones. Clients from before this feature refuse unknown fields, so they are not sent without it. Reads carry the newest six replies of a question, or three once it is settled on a job read, and `earlier_replies` counts the rest.

Limits: question 1000 bytes, detail 4 KiB, held step 500 bytes, option 300 bytes, reply 4 KiB, 10 follow-ups and 20 replies per question.

Changes add `job.question_changed` and `project.question_user_changed` to the project feed. Questions and replies are kept with their job.
