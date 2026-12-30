package main

// root maps one Go response struct to the browser type name it generates.
// Fields overrides a JSON field's TypeScript type without changing its
// runtime shape check: a leading "?" also marks it optional, so the browser
// keeps accepting responses from services that omit it. Overrides narrow
// strings to the literal unions views switch on; runtime checks stay string.
type root struct {
	TS     string
	Pkg    string
	Go     string
	Fields map[string]string
}

// external names a Go type whose browser type and validator stay hand-written.
type external struct {
	TS   string
	From string
}

const output = "webapp/src/generated/api-types.ts"

// Hand-written literal unions referenced by overrides.
const enumsModule = "../api-enums"

var enumNames = []string{"JobStatus", "NoteKind", "NoteStatus", "ProjectMapKind", "ReviewAttemptState", "ReviewChannel", "ReviewOutcome"}

var externals = map[string]external{}

const (
	reviewState   = "'open'|'merged'|'closed'|'unknown'"
	ciState       = "'unknown'|'pending'|'success'|'failure'|'not_required'"
	severity      = "'info'|'low'|'medium'|'high'|'unknown'"
	workStyle     = "'jobs'|'simple'|'stacked'|'develop'"
	workAmount    = "'light'|'standard'|'thorough'"
	messageOrigin = "'controller'"
	computerState = "'ok'|'tight'|'worse'|'quiet'"
	dropReason    = "'redundant'|'replaced'|'not_worth_it'|'not_needed'|'other'"
	questionState = "'open'|'replied'|'answered'|'withdrawn'"
)

var roots = []root{
	// Projects, workers and coordination.
	{TS: "Project", Pkg: "internal/server", Go: "projectValue", Fields: map[string]string{"handle": "?"}},
	{TS: "WorkerManagement", Pkg: "internal/workerview", Go: "Management"},
	{TS: "Worker", Pkg: "internal/server", Go: "workerValue"},
	{TS: "WorkerRetirementBlockers", Pkg: "internal/server", Go: "workerRetirementItems"},
	{TS: "WorkerRetirementBlockerGroups", Pkg: "internal/server", Go: "workerRetirementBlockers"},
	{TS: "WorkerRetirement", Pkg: "internal/server", Go: "workerRetirementStatus"},
	{TS: "WorkerPrimary", Pkg: "internal/jobs", Go: "primaryJob"},
	{TS: "WorkerPrimaryHistoryEntry", Pkg: "internal/jobs", Go: "primaryJobEntry", Fields: map[string]string{"reason": "'selected'|'cleared'|'job_reassigned'"}},
	{TS: "WorkerPause", Pkg: "internal/jobs", Go: "workerPause"},
	{TS: "WorkerWakeLocation", Pkg: "internal/jobs", Go: "wakeLocation", Fields: map[string]string{"kind": "?'codex'|'claude'|'routine'"}},
	{TS: "WorkerPauseHistoryEntry", Pkg: "internal/jobs", Go: "workerPauseEntry"},
	{TS: "WorkerRoleBrief", Pkg: "internal/jobs", Go: "roleBrief"},
	{TS: "ProjectRole", Pkg: "internal/inbox", Go: "Role", Fields: map[string]string{"state": "'held'|'vacant'|'vacant_holder_retired'"}},

	// Jobs.
	{TS: "JobSummary", Pkg: "internal/jobs", Go: "compactJob", Fields: map[string]string{"status": "JobStatus", "closed_as": "'done'|'dropped'", "drop_reason": dropReason}},
	{TS: "JobBlocker", Pkg: "internal/jobblocker", Go: "Entry"},
	{TS: "JobProgress", Pkg: "internal/jobs", Go: "progress"},
	{TS: "JobChecklistSummary", Pkg: "internal/jobs", Go: "remainingChecklist"},
	{TS: "JobWriter", Pkg: "internal/jobs", Go: "jobWriter", Fields: map[string]string{"writer": "'coordinator'|'other_worker'|'unknown'"}},
	{TS: "JobQuestionReply", Pkg: "internal/jobs", Go: "questionReply", Fields: map[string]string{"writer": "'user'|'worker'"}},
	{TS: "JobQuestion", Pkg: "internal/jobs", Go: "jobQuestion", Fields: map[string]string{"state": questionState}},
	{TS: "QuestionUser", Pkg: "internal/jobs", Go: "questionUser"},
	{TS: "MyQuestion", Pkg: "internal/jobs", Go: "myQuestion", Fields: map[string]string{"state": questionState, "job_status": "JobStatus"}},
	{TS: "AgentProblem", Pkg: "internal/jobs", Go: "agentProblem", Fields: map[string]string{"reason": "'unreachable'|'no_answer'"}},
	{TS: "JobFile", Pkg: "internal/jobs", Go: "jobFile", Fields: map[string]string{"kind": "'picture'|'page'"}},
	{TS: "MyQuestions", Pkg: "internal/jobs", Go: "myQuestionList"},
	{TS: "MyQuestionHistory", Pkg: "internal/jobs", Go: "myQuestionHistory"},
	{TS: "QuestionDevice", Pkg: "internal/jobs", Go: "questionDevice"},
	{TS: "QuestionDevices", Pkg: "internal/jobs", Go: "questionDeviceList"},
	{TS: "QuestionReceipt", Pkg: "internal/jobs", Go: "questionReceipt", Fields: map[string]string{"state": questionState}},
	{TS: "JobLogEntry", Pkg: "internal/jobs", Go: "jobLogEntry"},
	{TS: "JobWork", Pkg: "internal/jobs", Go: "jobWork"},
	{TS: "JobResult", Pkg: "internal/jobs", Go: "jobResult"},
	{TS: "JobCheck", Pkg: "internal/jobs", Go: "jobCheck"},
	{TS: "JobDoneWhenVersion", Pkg: "internal/jobs", Go: "doneWhenVersion"},
	{TS: "JobDrop", Pkg: "internal/jobs", Go: "jobDrop", Fields: map[string]string{"reason": dropReason}},
	{TS: "JobFinish", Pkg: "internal/jobs", Go: "jobFinish", Fields: map[string]string{"closed_as": "'done'|'dropped'", "what_changed": "'big'|'small'|'none'"}},
	{TS: "Job", Pkg: "internal/jobs", Go: "currentJob", Fields: map[string]string{"status": "JobStatus"}},
	{TS: "JobPublicSummary", Pkg: "internal/jobs", Go: "Summary"},
	{TS: "Checkpoint", Pkg: "internal/jobs", Go: "fullCheckpoint"},
	{TS: "LatestCheckpoint", Pkg: "internal/jobs", Go: "latestCheckpointResponse"},
	{TS: "JobUpdate", Pkg: "internal/jobs", Go: "fullUpdate"},
	{TS: "ChecklistItem", Pkg: "internal/jobs", Go: "checklistItem"},
	{TS: "JobChecklist", Pkg: "internal/jobs", Go: "checklistResponse"},
	{TS: "ChecklistHistoryEntry", Pkg: "internal/jobs", Go: "checklistEntry"},
	{TS: "DeliveryWait", Pkg: "internal/jobs", Go: "deliveryWait"},
	{TS: "DeliveryQuestion", Pkg: "internal/jobs", Go: "deliveryQuestion"},
	{TS: "DeliveryQuestions", Pkg: "internal/jobs", Go: "deliveryQuestions"},
	{TS: "DeliveryWorker", Pkg: "internal/jobs", Go: "deliveryWorker"},
	{TS: "DeliveryProgress", Pkg: "internal/jobs", Go: "deliveryProgress"},
	{TS: "DeliveryChecklist", Pkg: "internal/jobs", Go: "deliveryChecklist"},
	// The cards view omits the full-view fields.
	{TS: "DeliveryJob", Pkg: "internal/jobs", Go: "deliveryJob", Fields: map[string]string{"status": "JobStatus", "brief_preview": "?", "brief_preview_truncated": "?", "checklist": "?"}},
	{TS: "DeliveryPage", Pkg: "internal/jobs", Go: "deliveryPage"},
	{TS: "DeliverySnapshot", Pkg: "internal/jobs", Go: "deliveryResponse"},
	{TS: "NoteSummary", Pkg: "internal/jobs", Go: "noteSummary", Fields: map[string]string{"kind": "NoteKind", "status": "NoteStatus"}},
	{TS: "NotePage", Pkg: "internal/jobs", Go: "notePage"},
	{TS: "Note", Pkg: "internal/jobs", Go: "note", Fields: map[string]string{"kind": "NoteKind", "status": "NoteStatus"}},
	{TS: "NoteHistorySummary", Pkg: "internal/jobs", Go: "noteHistorySummary", Fields: map[string]string{"kind": "NoteKind", "status": "NoteStatus"}},
	{TS: "NoteRevision", Pkg: "internal/jobs", Go: "noteRevision", Fields: map[string]string{"kind": "NoteKind", "status": "NoteStatus"}},

	// Project map.
	{TS: "ProjectMapPhase", Pkg: "internal/projectmap", Go: "Phase"},
	{TS: "ProjectMapLink", Pkg: "internal/projectmap", Go: "Link"},
	{TS: "ProjectMapSummary", Pkg: "internal/projectmap", Go: "Summary", Fields: map[string]string{"kind": "ProjectMapKind"}},
	{TS: "ProjectMapEntry", Pkg: "internal/projectmap", Go: "Entry", Fields: map[string]string{"kind": "ProjectMapKind"}},
	{TS: "ProjectPullWeek", Pkg: "internal/projectmap", Go: "PullWeek"},
	{TS: "ProjectPulls", Pkg: "internal/projectmap", Go: "Pulls"},
	{TS: "ProjectMapOverview", Pkg: "internal/projectmap", Go: "Overview"},
	{TS: "ProjectMapHistorySummary", Pkg: "internal/projectmap", Go: "HistorySummary"},
	{TS: "ProjectMapRevision", Pkg: "internal/projectmap", Go: "Revision"},
	{TS: "JobWorkstream", Pkg: "internal/projectmap", Go: "JobWorkstream"},
	{TS: "JobWorkstreamHistoryEntry", Pkg: "internal/projectmap", Go: "JobWorkstreamHistory"},

	// Messages and events.
	{TS: "InboxItemAttention", Pkg: "internal/inbox", Go: "ItemAttention", Fields: map[string]string{"kind": "'pull_terminal'|'automatic_stop'|'stop'|'capture'|'evidence'|'health'|'rounds'"}},
	{TS: "RetirementForward", Pkg: "internal/inbox", Go: "retirementForward"},
	{TS: "InboxItem", Pkg: "internal/inbox", Go: "inboxItem", Fields: map[string]string{"origin_kind": "?" + messageOrigin}},
	{TS: "InboxPage", Pkg: "internal/inbox", Go: "inboxPage"},
	{TS: "WorkerInbox", Pkg: "internal/inbox", Go: "workerInbox"},
	{TS: "WorkerInboxes", Pkg: "internal/inbox", Go: "workerInboxes"},
	{TS: "InboxSnapshot", Pkg: "internal/inbox", Go: "inboxSnapshot"},
	{TS: "Message", Pkg: "internal/inbox", Go: "message", Fields: map[string]string{"origin_kind": "?" + messageOrigin}},
	{TS: "ConversationPage", Pkg: "internal/inbox", Go: "conversationPage"},
	{TS: "PageRecipient", Pkg: "internal/inbox", Go: "pageRecipient", Fields: map[string]string{"kind": "'holder'|'coordinator'|'next_holder'|'nobody'"}},
	{TS: "PersonReply", Pkg: "internal/inbox", Go: "PersonReply", Fields: map[string]string{"page": "'pull'|'job'|'worker'"}},
	{TS: "PageReply", Pkg: "internal/inbox", Go: "pageReply"},
	{TS: "PageQuestion", Pkg: "internal/inbox", Go: "pageQuestion", Fields: map[string]string{"state": "'open'|'answered'|'closed'"}},
	{TS: "PageConversation", Pkg: "internal/inbox", Go: "pageConversation"},
	{TS: "PageQuestions", Pkg: "internal/inbox", Go: "pageQuestions"},
	{TS: "MessageEvent", Pkg: "internal/core", Go: "Event", Fields: map[string]string{
		"type":    "'message.sent'|'message.seen'|'message.acknowledged'",
		"payload": "{origin_kind?: " + messageOrigin + "; conversation_id: string; recipient_worker_id: string; sender_worker_id?: string}",
	}},
	{TS: "MessageEventPage", Pkg: "internal/core", Go: "EventPage"},
	{TS: "ProjectMetadataEvent", Pkg: "internal/core", Go: "ProjectEventItem", Fields: map[string]string{"event_type": "import('../project-event-types').ProjectEventType"}},
	{TS: "ProjectMetadataPage", Pkg: "internal/core", Go: "ProjectEventPage"},

	// Presentation.
	{TS: "ReviewGroup", Pkg: "internal/presentationmodel", Go: "ReviewGroup"},
	{TS: "Presentation", Pkg: "internal/presentation", Go: "State", Fields: map[string]string{
		"headings": "Partial<Record<import('../presentation').HeadingKey, string>>",
		"theme":    "Partial<Record<import('../presentation').ThemeToken, string>>",
	}},
	{TS: "PresentationSnapshot", Pkg: "internal/presentation", Go: "Snapshot"},
	{TS: "PresentationRevision", Pkg: "internal/presentation", Go: "Revision"},

	// Ways of working.
	{TS: "WorkStylePreset", Pkg: "internal/workstylemodel", Go: "Style", Fields: map[string]string{"id": workStyle}},
	{TS: "WorkStyleAmount", Pkg: "internal/workstylemodel", Go: "Amount", Fields: map[string]string{"id": workAmount}},
	{TS: "WorkStyleSuggestion", Pkg: "internal/workstylemodel", Go: "Suggestion", Fields: map[string]string{"style": workStyle}},
	{TS: "WorkStyleCurrent", Pkg: "internal/workstylemodel", Go: "Current", Fields: map[string]string{"style": workStyle, "amount": workAmount}},
	{TS: "WorkStyleView", Pkg: "internal/workstylemodel", Go: "View", Fields: map[string]string{"reviews": "'ready'|'available'|'unavailable'"}},
	{TS: "WorkStyleChange", Pkg: "internal/workstylemodel", Go: "Change"},
	{TS: "WorkStyleReceipt", Pkg: "internal/workstylemodel", Go: "Receipt", Fields: map[string]string{"style": workStyle}},

	// Reviews.
	{TS: "ReviewAcceptedSeverity", Pkg: "internal/reviews", Go: "AcceptedSeverity"},
	{TS: "ReviewRunSummary", Pkg: "internal/reviews", Go: "RunSummary", Fields: map[string]string{"channel": "ReviewChannel", "outcome": "ReviewOutcome"}},
	{TS: "ReviewAttemptSummary", Pkg: "internal/reviews", Go: "AttemptSummary", Fields: map[string]string{"channel": "ReviewChannel", "state": "ReviewAttemptState"}},
	{TS: "ReviewAttemptItem", Pkg: "internal/reviews", Go: "AttemptHistoryItem", Fields: map[string]string{"channel": "ReviewChannel", "state": "ReviewAttemptState"}},
	{TS: "ReviewPullDiff", Pkg: "internal/reviews", Go: "PullDiff"},
	{TS: "ReviewRunLines", Pkg: "internal/reviews", Go: "RunLines"},
	{TS: "ReviewRunCounts", Pkg: "internal/reviews", Go: "ChannelRunCounts"},
	{TS: "ReviewCITiming", Pkg: "internal/reviews", Go: "CITiming"},
	{TS: "ReviewPullObservationHealth", Pkg: "internal/reviews", Go: "PullObservationHealth", Fields: map[string]string{
		"state":           "'not_enrolled'|'unavailable'|'waiting'|'current'|'comparison_changed'|'overdue'|'retrying'",
		"ci_gate_state":   "?" + ciState,
		"ci_review_check": "?'required'|'holding'",
	}},
	{TS: "ReviewObserverHealth", Pkg: "internal/reviews", Go: "ObserverHealth", Fields: map[string]string{"state": "'running'|'unavailable'|'unconfigured'"}},
	{TS: "ReviewAutoMerge", Pkg: "internal/reviews", Go: "PullAutoMerge", Fields: map[string]string{"method": "'merge'|'squash'|'rebase'"}},
	{TS: "ReviewMergeStatus", Pkg: "internal/reviews", Go: "MergeStatus", Fields: map[string]string{
		"state":              "'ready'|'blocked'|'pending'|'unknown'",
		"unavailable_action": "?'enable'|'disable'|'merge'",
	}},
	{TS: "ReviewMergeRequest", Pkg: "internal/reviews", Go: "MergeRequest", Fields: map[string]string{"state": "'waiting'|'dropped'"}},
	{TS: "ReviewPullStackWait", Pkg: "internal/reviews", Go: "PullStackWait", Fields: map[string]string{"channel": "ReviewChannel"}},
	{TS: "ReviewLevelledOff", Pkg: "internal/reviews", Go: "LevelledOff"},
	{TS: "ReviewLevelledOffChannels", Pkg: "internal/reviews", Go: "LevelledOffChannels"},
	{TS: "ReviewPullSummary", Pkg: "internal/reviews", Go: "PullSummary", Fields: map[string]string{
		"priority":          "?true",
		"parent_base_moved": "?true",
		"state":             reviewState,
		"ci_state":          ciState,
		"mergeability":      "'unknown'|'mergeable'|'conflicting'",
	}},
	{TS: "ReviewFindingRoute", Pkg: "internal/reviews", Go: "FindingRoute", Fields: map[string]string{"state": "'active'|'superseded'", "disposition": "'unadjudicated'|'accepted'|'rejected'|'deferred'"}},
	{TS: "ReviewOperationalProof", Pkg: "internal/reviews", Go: "OperationalProof"},
	{TS: "ReviewFinding", Pkg: "internal/reviews", Go: "FindingView", Fields: map[string]string{
		"severity":          severity,
		"display_severity":  "?" + severity,
		"original_severity": "?" + severity,
		"disposition":       "'unadjudicated'|'accepted'|'routed'|'rejected'|'deferred'",
	}},
	{TS: "ReviewSnapshot", Pkg: "internal/reviews", Go: "snapshotMeta"},
	{TS: "ReviewQueue", Pkg: "internal/reviews", Go: "QueueResponse"},
	{TS: "ReviewPull", Pkg: "internal/reviews", Go: "PullResponse"},
	{TS: "ReviewRuns", Pkg: "internal/reviews", Go: "RunsResponse"},
	{TS: "ReviewAttempts", Pkg: "internal/reviews", Go: "AttemptsResponse"},
	{TS: "ReviewRunDetail", Pkg: "internal/reviews", Go: "RunDetailResponse"},
	{TS: "ReviewQueuePrioritySettings", Pkg: "internal/reviews", Go: "QueuePriority"},
	{TS: "PullScheduling", Pkg: "internal/reviewexec", Go: "PullScheduling"},
	{TS: "ReviewScheduling", Pkg: "internal/reviewexec", Go: "Scheduling", Fields: map[string]string{"automatic_cli": "?", "reason": "?'authorizer_unavailable'|'provider_hold'"}},
	{TS: "ReviewAnchor", Pkg: "internal/reviewexec", Go: "Anchor"},
	{TS: "ReviewPolicyAssessmentChannel", Pkg: "internal/reviewexec", Go: "PolicyAssessmentChannel", Fields: map[string]string{"channel": "'cli'|'hosted'"}},
	{TS: "ReviewPolicyAssessment", Pkg: "internal/reviewexec", Go: "PolicyAssessment", Fields: map[string]string{"source": "'captured_comparison'", "state": "'sufficient'|'held'|'unconfigured'"}},
	// What changed.
	{TS: "JobChange", Pkg: "internal/jobs", Go: "Change", Fields: map[string]string{"size": "'big'|'small'"}},
	{TS: "JobChanges", Pkg: "internal/jobs", Go: "Changes"},
	// Search.
	{TS: "SearchCounts", Pkg: "internal/search", Go: "Counts"},
	{TS: "SearchItem", Pkg: "internal/search", Go: "Item", Fields: map[string]string{"kind": "'job'|'note'|'finding'"}},
	{TS: "SearchResults", Pkg: "internal/search", Go: "Results", Fields: map[string]string{"kind": "?'job'|'note'|'finding'"}},
	// Module-owned views.
	{TS: "ReviewSize", Pkg: "internal/reviewsize", Go: "Assessment"},
	{TS: "BackupHealthRow", Pkg: "internal/backuphealth", Go: "Row", Fields: map[string]string{"state": "import('../backup-health-model').BackupState"}},
	{TS: "BackupHealth", Pkg: "internal/backuphealth", Go: "Snapshot"},
	{TS: "UsageWindow", Pkg: "internal/computers", Go: "UsageWindow"},
	{TS: "ClaudeWindow", Pkg: "internal/computers", Go: "ClaudeWindow"},
	{TS: "ExpectedResets", Pkg: "internal/computers", Go: "ExpectedResets"},
	{TS: "ClaudeUsage", Pkg: "internal/computers", Go: "ClaudeUsage"},
	{TS: "CodexUsage", Pkg: "internal/computers", Go: "CodexUsage"},
	{TS: "ComputerUser", Pkg: "internal/computers", Go: "User"},
	{TS: "ComputerGroup", Pkg: "internal/computers", Go: "Group"},
	{TS: "ComputerReading", Pkg: "internal/computers", Go: "Reading"},
	{TS: "ComputerEvent", Pkg: "internal/computers", Go: "Event", Fields: map[string]string{"state": computerState}},
	{TS: "Computer", Pkg: "internal/computers", Go: "Computer", Fields: map[string]string{"state": computerState + "|'off'"}},
	{TS: "Computers", Pkg: "internal/computers", Go: "List"},
	{TS: "PhoneAlert", Pkg: "internal/instancehealth", Go: "PhoneAlert"},
	{TS: "PhoneAlertList", Pkg: "internal/instancehealth", Go: "PhoneAlertList"},
	{TS: "WorkerContact", Pkg: "internal/core", Go: "WorkerPresenceItem"},
	{TS: "WorkerPresence", Pkg: "internal/core", Go: "WorkerPresence"},
	{TS: "NextReviews", Pkg: "internal/reviewexec", Go: "NextReviews"},
	{TS: "NextReviewSourceProgress", Pkg: "internal/reviewexec", Go: "NextReviewSourceProgress"},
	{TS: "ReviewQueuePriority", Pkg: "internal/reviewexec", Go: "QueuedPull"},
	{TS: "NextReviewChannel", Pkg: "internal/reviewexec", Go: "NextReviewChannel"},
	{TS: "ReviewSourceReviewState", Pkg: "internal/reviewexec", Go: "SourceReviewStateSummary"},
	{TS: "ReviewSourceReadiness", Pkg: "internal/reviewexec", Go: "SourceReadinessAssessment"},
	{TS: "ReviewQueuedPosition", Pkg: "internal/reviewexec", Go: "QueuedReviewPosition"},
	{TS: "HostedLaneHold", Pkg: "internal/reviewexec", Go: "HostedLaneHold"},
	{TS: "ReviewRoundProgress", Pkg: "internal/reviewexec", Go: "RoundProgressChannel"},
	{TS: "ReviewCancelledWait", Pkg: "internal/reviewexec", Go: "CancelledWait"},
	{TS: "ReviewProgressItem", Pkg: "internal/reviewexec", Go: "RoundProgressItem"},
	{TS: "ReviewProgress", Pkg: "internal/reviewexec", Go: "RoundProgress"},
	{TS: "ReviewActivityEvidence", Pkg: "internal/reviewexec", Go: "ActivityEvidence"},
	{TS: "ReviewSubmissionEvidence", Pkg: "internal/reviewexec", Go: "SubmissionEvidence"},
	{TS: "ReviewSourceRetry", Pkg: "internal/reviewexec", Go: "SourceRetry"},
	{TS: "ReviewReplyWait", Pkg: "internal/reviewexec", Go: "HostedReplyWait"},
	{TS: "PublicLink", Pkg: "internal/publicsitemodel", Go: "Link"},
	{TS: "PublicCard", Pkg: "internal/publicsitemodel", Go: "Card"},
	{TS: "PublicLane", Pkg: "internal/publicsitemodel", Go: "WorkerLane"},
	{TS: "PublicRound", Pkg: "internal/publicsitemodel", Go: "PublicRound"},
	{TS: "PublicReview", Pkg: "internal/publicsitemodel", Go: "PublicReview"},
	{TS: "PublicContent", Pkg: "internal/publicsitemodel", Go: "Content"},
	{TS: "PublicSnapshot", Pkg: "internal/publicsite", Go: "Snapshot"},
	{TS: "PublicChange", Pkg: "internal/publicsite", Go: "PublicEvent"},
	{TS: "PublicHistoryItem", Pkg: "internal/publicsite", Go: "HistoryItem"},
	{TS: "PublicHistory", Pkg: "internal/publicsite", Go: "History"},
	{TS: "ReviewSourceObservation", Pkg: "internal/reviewexec", Go: "SourceObservation"},
	{TS: "ReviewSourceCISummary", Pkg: "internal/reviewexec", Go: "SourceCISummary"},
	{TS: "ReviewOperationWait", Pkg: "internal/reviewexec", Go: "OperationWait"},
	{TS: "PresentationModelConfig", Pkg: "internal/presentationmodel", Go: "Config"},
	{TS: "ReviewAllowanceObservation", Pkg: "internal/reviewexec", Go: "AllowanceObservation"},
}
