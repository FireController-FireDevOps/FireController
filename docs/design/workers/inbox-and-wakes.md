# What wakes a worker?

## Invariants

- **TESTED** A seen message stays pending until acknowledged. [TestPendingInboxDefaultsFindUnhandledBehindHandledHistory](../../../internal/mcpadapter/pending_inbox_test.go)
- **TESTED** Only the recipient can acknowledge a message. [TestRetryReceiptsAndRecipientOnlyState](../../../internal/inbox/inbox_test.go)
- **TESTED** A new claim replaces the previous location. [TestWakeLocationLastClaimWins](../../../internal/jobs/wake_location_test.go)
- **TESTED** Reminders join other wake events and stop on acknowledgment. [TestInboxReminderCoalescesAndStopsOnAcknowledgment](../../../tools/wake/notifier_test.go)
- **UNTESTED** Delivery always respects a pause and the newest claim, including retries.

## From send to acknowledgment

A direct message goes to a worker ID. A job, role or project address resolves to its current assignee, role holder or contact when sent. Later reassignment leaves that delivery alone. [Retirement](lifecycle.md#work-pause-and-handoff) explicitly forwards pending work.

The inbox is durable. A preview, a read, a wake and an acknowledgment are separate events. Read the full body before acting. Only the recipient can mark its delivery handled. After reconnecting, use the inbox to recover pending work even if an event was missed. See [message events](../../message-events.md) and [decisions D04 and D06](../../decisions.md).

## From event to chat

- **Trigger.** New messages and jobs becoming ready can wake a worker. An assignment already blocked or parked waits until active. Editing progress does not wake the assignee. A quiet [contact feed](../../project-roles.md#contact-feed) writes notices without adding wake traffic.
- **Destination.** The chat claims the worker once. An eligible Codex self-claim or host-spawned Claude Code self-claim can use the host helper without a separate worker profile. Another worker's claim cannot enroll it. A local per-worker watcher takes precedence. No claim means no chat delivery. A chat acting for multiple workers must pause each one to stop all its wakes.
- **Timing.** The default helper waits for 20 seconds of quiet, up to 60 seconds per burst. Local wakes are spaced at least two minutes apart by default. A routine uses its own interval, initially 15 minutes. The helper builds the digest just before delivery.
- **Reminder.** After an hour, the oldest unacknowledged message can wake the same chat again. Further reminders are four hours apart. A due reminder joins an arrival in one wake. A delivered wake leaves acknowledgment to the worker.

**VIOLATION**. The worker-profile path can still send to Codex or Claude Code after a failed pause read if subsequent reads succeed. A retry can also reuse a location and pause decision from before a new claim or pause. The host feed rechecks before each attempt. See `tools/wake/notifier.go:221–227,244–248,265–288`.

[Wake rules](../../worker-wake.md#wake-rule), [worker pause](../../worker-pause.md) and [inbox waits](../../message-wait.md) cover timing and recovery. [TestReadyEventsOnlyForActiveAssignedJobs](../../../internal/jobs/assignment_events_test.go) and [TestRoutineWakeCoalescesAndUsesLiveInterval](../../../tools/wake/notifier_test.go) pin the trigger and routine behaviour.
