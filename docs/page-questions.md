# Messages from a page

**In short:** a person can message an agent from its own page or a job page, and the coordinator from a PR page. The replies show on that page and in the person's own inbox. FireController never answers by itself: there is no model call and nothing that charges per use.

## Who gets it

| From | It goes to |
| --- | --- |
| A worker's page | That worker. A retired one refuses it with `409 worker_retired` |
| A job somebody has | The agent that has the job |
| A job nobody has | Whoever takes the job next. It waits until then, and the page says so |
| A finished job whose agent has been retired, or that never had one | The project's [coordinator](project-roles.md), because nobody will take that job again |
| A PR | The project's coordinator |

The page says who it goes to before it is sent, and that everyone who can read the project can see it. A PR or finished job in a project without an active coordinator refuses the message with `409 no_role_holder`, and the page says what to set. Replying from the inbox says the same as the page.

**An unanswered message follows its job.** When the job gets another agent, the message moves to that agent and leaves the old one's inbox. When nobody has the job any more, it waits for the next agent. A message that was answered or closed stays where it was.

**A waiting message can't be left behind.** Finishing a job that nobody has, while a message waits on it and the project has no coordinator, is refused with `409 messages_waiting`. Give the job to an agent or set the coordinator first. When a job loses its agent as it finishes, its waiting messages go to the coordinator, or stay with that agent when the project has none.

## Sending

- Anyone whose sign-in can write to the project can send one. Read-only sign-ins see the messages and replies but can't write.
- It is an ordinary [question message](local-api.md#durable-messages), so it wakes the agent and stays open until it is answered or closed. It holds the text, a link to the page and how to reply.
- **A conversation belongs to the person who started it.** Writing again on the same page goes on with it. Someone else starts their own (`403 not_your_conversation`). Conversations from before people had inboxes belong to nobody, and stay on their page.

## Replying

The agent replies to the message, addressed to its sender, as for any question. Agents need no new tool. A reply belongs to the message it answers and settles only that one. An agent that no longer has the job can still reply: the reply is shown with "no longer has this job", and the message stays open for whoever has it now. Messages agents send each other in the same conversation are not addressed to the page and are not shown there. Closing the message with a reason shows the reason.

The sender is a "Page questions" worker that FireController creates per project on the first message. It is already retired, so it is in no roster, wake or assignment. The only messages it accepts are replies in a page conversation. It also holds the messages that wait for a job's next agent.

## Reading replies

A new reply shows in the person's [inbox](job-questions.md#where-it-shows) under "Replies to you", from every project their login can change. It [notifies the person's phone](job-questions.md#on-a-phone) when they turned that on. It isn't in the number on the tab or the app's icon, which counts only questions that need an answer. It stays there until the person presses **Mark as read** or writes back. Both clear exactly the replies that were on the screen, so any other stays new. An unread reply is always shown with the message it answers, however old, on the page and in the inbox.

[Retention](database-retention.md) keeps a conversation with an unread reply, however old, while its person can still change the project.

## API

- `POST /api/v1/projects/{project_id}/page-questions` (project write, `Idempotency-Key` required) takes `{page, page_id, question, conversation_id?, read_reply_ids?, project_id?}`. `page` is `pull` with a PR number, `job` with a job ID or `worker` with a worker ID, and it must exist in the project. A message is at most 8 KiB. `conversation_id` goes on with the person's own conversation from the same page, and `read_reply_ids` are the unread replies they were shown, at most a hundred. `project_id` lets a signed-in person write to another project than the open one. It returns the usual message receipt, plus [`worker_notice`](worker-pause.md#what-senders-are-told) when the agent is paused or cannot be woken and the request asks for it.
- `GET /api/v1/projects/{project_id}/page-questions?page=…&page_id=…` (project read) returns `to`, who a new message goes to now (`holder`, `next_holder`, `coordinator` or `nobody`), and the newest 10 conversations on that page, each with its newest 20 messages and 20 replies, the person's own unread replies (at most a hundred) and the messages these answer. `truncated` is true when older ones are left out.
- `POST /api/v1/projects/{project_id}/page-questions/read` (browser session, project write) takes `{project_id, conversation_id, reply_ids}`: the unread replies the person was shown.
- Unread replies are in `replies` of [`GET …/my-questions`](job-questions.md#api): the newest hundred conversations, each with `to` as above. `replies_more` is true when there are others.

Each message, move, reply, close and read adds a `page_question.changed` event to the project feed. `reply_pushes` holds the notifications still to send. `page_questions` links a message to its page, `page_question_people` a conversation to its person, and `page_replies` a reply to its message with the unread and late marks. Retention removes them with the conversation.
