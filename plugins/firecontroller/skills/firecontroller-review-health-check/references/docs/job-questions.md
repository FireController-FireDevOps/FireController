# Job questions

**In short:** an agent can ask the user a question on a job. The question holds one named step, or the whole job, until it is settled. It goes to the inbox of whoever asked for the job, or of everyone on the project. They answer there or on the job page, and the answer goes to the agent as a message.

Ask the user about real choices in how something looks or works for them, or when only they can act, like signing in. Decide technical questions yourself and say what you chose. If unsure, ask the project coordinator first. They answer what they can and take the rest to the user.

Use a job whose title says what the work is. Explain in plain words what would change for the user or what you need them to do. Leave out test codes and file paths. Recommend an option when there’s a choice. Only reopen a settled question if new facts change the answer.

Agents ask each other with an [inbox question](local-api.md#durable-messages). A person who wants to tell or ask an agent something [messages it from the job page](page-questions.md).

## People and their inboxes

People are **users** and agents are **workers**. Each has their own inbox. They are separate records: a user can't be assigned a job, woken, paused or retired, and a worker can't answer as a user.

- **The first thing someone does in their own name makes their profile:** saying what to call them, answering, messaging an agent or turning on notifications. Only looking at the website makes nobody, because agents open it too. Someone new already sees the questions for everyone.
- **Their inbox asks once what agents should call them.** Until they answer they are "User 1", or the next free number. A login's label is never used as a name. No two people can have the same name, and nobody can be called "everyone".
- **Anyone whose login can change the project can change their own name and answer their own questions**, whatever worker is selected. Neither needs permission to manage the project.
- **Two logins are two people.** Someone who uses several devices signs in with the same login on each.
- Only a signed-in browser session acts as a user. A bearer credential, the CLI and MCP can't answer a question, even with administrator permission.
- Someone is **on the project** when they have a profile and their login can change it now. `people_list` or `roles people` lists their names.

## Who a question goes to

1. The person the agent names in `for_user`. An agent does this when only that person can decide.
2. Otherwise whoever asked for the job, when the job records them in `asked_by`.
3. Otherwise everyone on the project. If nobody is on it yet, the question waits for the first person who is.

**The first person to answer a question for everyone keeps it.** An option settles it. After a typed answer the question leaves the other people's inboxes, and follow-ups go back to the person who wrote it. A second answer that arrives later is refused.

A question for one person can be answered only by them. Others see it on the job page, marked as theirs. The agent can send an unsettled question to someone else or to everyone with the action `send_to`; it then needs a new answer.

When that person can no longer change the project, the question stays theirs and the job's agent gets one message each time that happens, so it can ask someone who can decide. That also goes for a new question about a job they asked for. When neither the job's agent nor the one that asked is active any more, the message waits for the job's next agent. It can't send them a follow-up (`409 person_not_on_project`).

## Asking

An agent asks with `job_question_ask` or `jobs ask`. A question has:

- the question itself, which should make sense on its own, and optional detail
- two to four options with one recommended, when there are clear choices
- up to twelve [pictures or pages](job-files.md) already on the job, which show with the question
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

- **Inbox** opens on the user's own questions from every project their login can change: what needs an answer, what waits for an agent, and the newest settled ones. Under "Agents not answering" it lists jobs whose agent [couldn't be reached or didn't answer](job-state.md#quiet-work), for whoever asked for the job, else everyone on the project, until the job moves. New [replies to messages they sent](page-questions.md#reading-replies) are listed too. Settled questions are under "Earlier questions". The number on the tab counts only questions that need an answer. **Workers' inboxes**, beside the heading, leads to [the workers' own pages](browser-guide.md#a-workers-page).
- **The jobs list** opens with "Needs you": jobs that wait entirely for the user, with the question. Other jobs are grouped by status, and one with a held step says it has a question for the user. Choosing a status or worker shows only what was chosen.
- **The job page** shows the job's questions at the top. The user can answer there too.

The Inbox and job page show the same conversation. The top line says whose turn it is. Labelled agent messages sit on the left and people's messages on the right. Only the signed-in person's own messages say “You”. The original choices and files stay available after answering. A settled answer matching a choice marks it in the list.

After an answer, a confirmation stays where the question was until the user leaves the page: the question, the answer and who got it. It also says where to find the question later. While confirmations are mixed with open questions, the group is headed “Questions”. An agent follow-up replaces the confirmation and asks for the next answer.

Pages that only show the Inbox badge request the count alone. Jobs, worker detail and Inbox keep the full read. A phone that can clear notifications also keeps that read on every page so it knows which questions were settled and which replies remain unread.

The open project updates live. Questions in other projects are read again once a minute. They can be answered in the inbox however many projects there are, but opening the job in a project beyond the eight in the project switcher asks the person to sign in to it.

## Every answer in one place

- **Agents** read what people were asked and answered across the project with `job_questions_list`, `jobs questions` or the API: newest first, finished jobs included. Each answer has its own row with the question, the agent's last follow-up before it, the options, the recommendation, who answered and when. A question that waits for an answer, or was withdrawn without one, has a row too.
- **`as_recommended`** compares the exact texts, so a typed answer that agrees in other words is `false`. It is left out when nothing was recommended.
- **A person** finds their own under "Earlier questions" in the Inbox, from every project they can change. Each shows the question, what the agent recommended and what they answered, with the whole conversation one tap away. Opening the section reads them 50 at a time, back to the first. It keeps the questions they answered that later went to someone else.
- Visitors never see any of this.

## On a phone

In their inbox a user can turn on notifications for the device they are using. Each new question and each new [reply to a message they sent](page-questions.md#reading-replies) then sends a notification, with or without a sound, and the app's icon shows how many questions need an answer. Replies don't count in that number. Tapping the notification opens the inbox with that question at the top of the screen, also when it has been answered since. For a reply it opens that conversation.

- It works on an iPhone or iPad with iOS 26 or later, when the site is opened from its Home Screen icon. An older icon may need adding again. Other browsers and ordinary browser windows don't get the switch.
- One icon covers every project the user can change. Each Home Screen icon and each device is set up on its own, so two icons on one phone notify twice.
- There is no choice for the number alone, because Apple shows every notification.
- While the app is open the number is always current. While it is closed only a new question or reply updates it, because Apple allows no update without a notification. So it can stay too high after questions are answered elsewhere, until the app is opened.
- Opening the app, or coming back to it, also clears this device's notifications for questions that are settled and replies that are read, wherever that was done. This uses an empty background script, `/notifications.js`, which keeps no pages. If it fails, notifications still arrive and the user clears them by hand.
- A follow-up on an existing question changes the number the next time the app opens or a new question arrives, without a notification of its own.
- Replies wait 30 to 60 seconds, so several close together in one conversation make one notification, with the newest. A reply that is read by then sends none. Questions aren't gathered: each sends its own, straight away.
- Agents not answering, closed messages, automatic notices and messages between agents don't notify.
- A notification is saved with its question or reply. If Apple can't be reached it is tried again for an hour, then dropped, and the inbox says the last one failed. It isn't sent if the question was answered or withdrawn first, or the reply was read.
- Access is checked again right before each notification leaves.
- The message is encrypted for that one device. It holds the agent's name, the project's name and the start of the question or reply.
- A question for everyone notifies each person on the project. Someone who can no longer change the project gets nothing. Signing out turns the device off. A sign-in that simply runs out leaves it on, so questions still arrive.
- FireController sends only to Apple's push service (`*.push.apple.com`), so its host needs outbound HTTPS there. The signing key comes from the instance's own key; there is nothing to set up.

## API

- `POST /api/v1/projects/{project_id}/jobs/{job_id}/questions` (project write, worker required) takes `{question, detail?, options?, recommended?, held_step?, whole_job?, for_user?, files?}`. `files` holds IDs of [files on the job](job-files.md). `for_user` is a name or ID from the people list, or `everyone`. A name that could mean two people is refused with `409 person_unclear`, which lists their IDs.
- `PATCH /api/v1/projects/{project_id}/jobs/{job_id}/questions/{question_id}` (project write, worker required) takes `{expected_revision, action, text?, for_user?}`. `action` is `accept`, `follow_up` or `withdraw`, where the last two need `text`, or `send_to`, which needs `for_user`.
- `GET /api/v1/projects/{project_id}/job-questions` (project read) returns [every answer](#every-answer-in-one-place) as `{items, cursor, has_more}`. All filters are optional: `person` (who answered, by name or ID), `job_id`, `since` (an RFC 3339 time: answered since then, or asked since then when unanswered), `state`, `limit` (20 unless set, 100 at most) and `cursor`. `state` is the question's state now. A page ends early at about 256 KiB, so texts are never cut.
- `GET /api/v1/projects/{project_id}/people` (project read) returns `{project_id, items: [{id, name}]}`: the people on the project.
- `GET /api/v1/projects/{project_id}/my-questions` (browser session) returns `{user, needs_name, needs_answer, waiting_for_agent, closed, agent_problems, replies, replies_more, needs_answer_count}`, and `files` when a question has [pictures or pages](job-files.md). `question_id` selects one question. On its own, `view=count` returns only `{needs_answer_count}` for the same person across the same writable projects. The lists hold the first hundred, and `needs_answer_count` is exact. `user` is null for someone without a profile, and `needs_name` is true until they give a name.
- On its own, `view=delivery` returns the same exact `needs_answer_count` for the Inbox badge, `project_count` for open questions this person can answer in the current project, and `items` with the first three in Inbox order. Each has only the question ID, question and job title. The count and list use the same writable projects and question ownership check as Inbox. A read-only project gets zero and an empty list for its panel.
- On its own or with a `cursor`, `view=history` returns 50 of this person's settled questions, newest first, as `{items, files, cursor, has_more}`.
- `POST /api/v1/projects/{project_id}/my-questions/{question_id}/answers` (browser session, project write) takes `{project_id, expected_revision}` with `option` or `reply`. `project_id` is the question's project, which can differ from the open one. The receipt's `outcome` is `delivered`, with the agent's name in `sent_to`, or `waiting_for_assignee`.
- `POST /api/v1/projects/{project_id}/my-profile` (browser session, project write) takes `{name}`, the name agents see for the person signed in. A name someone else has is refused with `409 name_taken`.
- `GET /api/v1/projects/{project_id}/question-devices` (browser session) returns `{key, devices}`: the key a browser subscribes with, and the user's devices.
- `POST /api/v1/projects/{project_id}/question-devices` (browser session, project write) takes `{endpoint, p256dh, auth, silent}` from the browser's subscription. It adds the device or changes `silent`. A user can have ten.
- `POST /api/v1/projects/{project_id}/question-devices/{device_id}/remove` (browser session, project write) takes `{}`.

A job read includes `questions` when the request has the header `X-FC-Job-Questions: 1`: every unsettled question and the newest five settled ones. Clients from before this feature refuse unknown fields, so they are not sent without it. A question's `user_name` is who it is with now, and empty while it is for everyone. `asked_by` on the job, `{id, name}`, and `user_id` on each reply a person wrote need `X-FC-Job-People: 1`. Reads carry the newest six replies of a question, or three once it is settled on a job read, and `earlier_replies` counts the rest.

Limits: question 1000 bytes, detail 4 KiB, held step 500 bytes, option 300 bytes, reply 4 KiB, 10 follow-ups and 20 replies per question.

Changes add `job.question_changed` and `project.question_user_changed` to the project feed. Questions and replies are kept with their job.
