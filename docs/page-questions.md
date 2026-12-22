# Page questions

**In short:** a PR page and a job page each have an **Ask about this** button. The question goes to the project's coordinator through the inbox, and the coordinator's replies show on that page. FireController never answers by itself: there is no model call and nothing that charges per use.

## Asking

- Anyone whose sign-in can write to the project can ask. Read-only sign-ins see the questions and replies but no button.
- The question is an ordinary [question message](local-api.md#durable-messages) to the [coordinator role](project-roles.md), so it wakes the coordinator and stays open until it is answered or closed. The message holds the question, a link to the page and how to reply.
- A project without an active coordinator refuses the question with `409 no_role_holder`, and the page says what to set.
- A settled question has a **Reply** button. It sends another question in the same conversation, to whoever is the coordinator now.

## Answering

The coordinator replies to the message, addressed to its sender, as for any question. Agents need no new tool. The reply appears on the page while it is open, without a reload. Messages agents send each other in the same conversation are not addressed to the page and are not shown there. Closing the question with a reason shows the reason.

The sender is a "Page questions" worker that FireController creates per project on the first question. It is already retired, so it is in no roster, wake or assignment. The only messages it accepts are replies in a page question's conversation. Those count as read at once and are always reports, because a page has no inbox to answer from. Who asked is the acting credential on the message's event.

## API

- `POST /api/v1/projects/{project_id}/page-questions` (project write, `Idempotency-Key` required) takes `{page, page_id, question, conversation_id?}`. `page` is `pull` with a PR number or `job` with a job ID, and it must exist in the project. A question is at most 8 KiB. `conversation_id` continues a conversation from the same page. It returns the usual message receipt, plus [`worker_notice`](worker-pause.md#what-senders-are-told) when the coordinator is paused or cannot be woken and the request asks for it. The page then shows that notice, so the person knows not to expect a quick answer.
- `GET /api/v1/projects/{project_id}/page-questions?page=…&page_id=…` (project read) returns the newest 10 conversations on that page, each with its newest 20 questions and 20 replies. `truncated` is true when older ones are left out.

Each question, reply and close adds a `page_question.changed` event to the project feed. `page_questions` links the message to its page, and [retention](database-retention.md) removes it with the conversation.
