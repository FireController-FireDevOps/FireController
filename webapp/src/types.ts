export type { WorkerManagement, WorkerInbox, WorkerInboxes, WorkerWakeLocation } from './generated/api-types';
export interface JobWriter {
  writer: 'coordinator' | 'other_worker' | 'unknown';
  worker_id?: string;
}
export type {
  Project,
  Worker,
  ProjectMapPhase,
  ProjectMapLink,
  ProjectMapSummary,
  ProjectMapEntry,
  ProjectMapHistorySummary,
  ProjectMapRevision,
  JobWorkstream,
  JobWorkstreamHistoryEntry,
  NoteSummary,
  Note,
  NoteHistorySummary,
  NoteRevision,
} from './generated/api-types';
import type { NoteSummary } from './generated/api-types';
export type {
  DeliveryWorker,
  DeliveryProgress,
  DeliveryChecklist,
  DeliveryJob,
  DeliveryPage,
  DeliverySnapshot,
} from './generated/api-types';
export interface DeliveryOptions {
  collection?: 'workers' | 'jobs';
  view?: 'cards';
  worker_limit?: number;
  job_limit?: number;
  worker_cursor?: string;
  job_cursor?: string;
}
export interface PageOptions {
  limit?: number;
  cursor?: string;
}
export interface Page<T> {
  items: T[];
  cursor?: string;
  has_more: boolean;
}
export interface JobSummary {
  id: string;
  title: string;
  worker_id: string;
  status: 'active' | 'parked' | 'blocked' | 'completed';
  revision: number;
  progress_summary?: string;
  blocker?: string;
  progress_truncated?: boolean;
  blocker_truncated?: boolean;
}
export interface JobProgress {
  summary: string;
  next: string;
  blocker: string;
  evidence: string[];
}
export interface JobResumeChecklist {
  revision: number;
  remaining: ChecklistItem[];
  completed: number;
  total: number;
}
export interface Job extends JobSummary {
  created_by?: JobWriter;
  instructions_by?: JobWriter;
  project_id: string;
  brief: string;
  created_at: string;
  updated_at: string;
  progress?: JobProgress;
  checklist?: JobResumeChecklist;
  notes?: Page<NoteSummary>;
  blocked_by?: string[];
}
export interface JobAuthoredSummary {
  job_id: string;
  job_revision: number;
  revision: number;
  title: string;
  body: string;
}
export interface JobWait {
  id: string;
  kind: 'job' | 'person' | 'text' | 'ci' | 'pr_merged';
  job_id?: string;
  worker_id?: string;
  text?: string;
  pull_number?: number;
}
export interface JobWaitView extends Job {
  blockers: JobWait[];
}
export interface JobRevisionState {
  id: string;
  project_id: string;
  title: string;
  brief: string;
  worker_id: string;
  status: JobSummary['status'];
  revision: number;
  created_at: string;
  updated_at: string;
  progress?: JobProgress;
}
export interface JobHistoryEntry {
  revision: number;
  actor_id: string;
  state: JobRevisionState;
  created_at: string;
}
export interface Checkpoint {
  id: string;
  project_id: string;
  job_id: string;
  job_revision: number;
  sequence: number;
  actor_id: string;
  worker_id: string;
  done: string;
  next: string;
  blocker: string;
  evidence: string[];
  created_at: string;
}
export interface LatestCheckpoint {
  job_id: string;
  job_revision: number;
  checkpoint: Checkpoint | null;
}
export interface JobUpdate {
  id: string;
  project_id: string;
  job_id: string;
  job_revision: number;
  sequence: number;
  actor_id: string;
  worker_id: string;
  body: string;
  evidence: string[];
  created_at: string;
}
export interface ChecklistItem {
  id: string;
  text: string;
  done: boolean;
}
export interface JobChecklist {
  job_id: string;
  job_revision: number;
  revision: number;
  items: ChecklistItem[];
}
export interface ChecklistHistoryEntry {
  revision: number;
  job_revision: number;
  actor_id: string;
  worker_id: string;
  items: ChecklistItem[];
  created_at: string;
}
export type ProjectMapKind = 'workstream' | 'return_point' | 'section';
export interface ProjectMapOptions extends PageOptions {
  kind?: ProjectMapKind;
  archived?: boolean;
}
export interface JobOptions extends PageOptions {
  worker_id?: string;
  status?: JobSummary['status'] | 'open';
}
export interface InboxOptions extends PageOptions {
  unread?: boolean;
  unacknowledged?: boolean;
}
export interface InboxItem {
  historical_import?: true;
  id: string;
  conversation_id: string;
  sender_worker_id: string;
  recipient_worker_id: string;
  preview: string;
  preview_truncated: boolean;
  seen: boolean;
  acknowledged: boolean;
  created_at: string;
}
export interface Message {
  historical_import?: true;
  id: string;
  conversation_id: string;
  sender_worker_id: string;
  recipient_worker_id: string;
  reply_to_message_id?: string;
  body: string;
  created_at: string;
}
export interface ConversationPage extends Page<Message> {
  conversation_id: string;
  root_message_id: string;
}
export interface InboxSnapshot {
  inbox: Page<InboxItem>;
  event_cursor: string;
}
export interface MessageEvent {
  sequence: number;
  project_id: string;
  type: 'message.sent' | 'message.seen' | 'message.acknowledged';
  resource_id: string;
  revision: number;
  actor_id: string;
  payload: {
    conversation_id: string;
    recipient_worker_id: string;
    sender_worker_id?: string;
  };
  created_at: string;
}
export interface MessageEventPage extends Page<MessageEvent> {
  cursor: string;
  timed_out: boolean;
}
export type LiveStatus = 'connecting' | 'live' | 'reconnecting' | 'closed';
export interface WatchCallbacks {
  snapshot(value: InboxSnapshot): void | Promise<void>;
  events(value: MessageEventPage): void | Promise<void>;
  status(value: LiveStatus): void;
}

export type ReviewChannel = 'cli' | 'hosted' | 'manual' | 'subagent';
export type ReviewOutcome =
  'completed' | 'active' | 'prepared' | 'posting' | 'failed' | 'cancelled' | 'rate_limited' | 'uncertain' | 'unknown';
export type ReviewAttemptState = ReviewOutcome | 'preparing' | 'held';
export type ReviewRunCounts = Record<ReviewChannel, number>;
export interface ReviewAcceptedSeverity {
  critical: number;
  major: number;
  minor: number;
  trivial: number;
  unknown: number;
  complete: boolean;
}
export interface ReviewRunSummary {
  files?: number;
  accepted_severity?: ReviewAcceptedSeverity;
  current_accepted_severity?: ReviewAcceptedSeverity;
  current_accepted?: number;
  current_routed?: number;
  current_pending_fixes?: number;
  retained_undecided?: number;
  source: string;
  id: string;
  pull_number: number;
  source_run_id: string;
  channel: ReviewChannel;
  head_sha: string;
  reviewer: string;
  scope: string;
  coverage_limits: string[];
  outcome: ReviewOutcome;
  attributable: boolean;
  complete: boolean;
  started_at: string;
  finished_at: string;
  found: number;
  accepted: number;
  routed: number;
  finalized: boolean;
  fixed: number;
}
export interface ReviewAttemptSummary {
  source_attempt_id: string;
  channel: ReviewChannel;
  head_sha: string;
  state: ReviewAttemptState;
  started_at: string;
  finished_at: string;
  duration_seconds: number | null;
  source_run_id: string;
  trigger_id: string;
  provider_review_id: string;
  reason?: string;
}
export interface ReviewSize {
  pull_number: number;
  message: string;
  suggested_max_pr_files?: number;
  max_review_files?: number;
  files?: number;
  remaining_files?: number;
  excess_files?: number;
  completed_reviews?: number;
  retained_reviews?: number;
  above_suggested?: boolean;
  unavailable?: boolean;
}
export interface ReviewPullSummary {
  number: number;
  title: string;
  state: 'open' | 'merged' | 'closed' | 'unknown';
  head_sha: string;
  base_ref: string;
  base_sha: string;
  ci_state: 'unknown' | 'pending' | 'success' | 'failure' | 'not_required';
  mergeability: 'unknown' | 'mergeable' | 'conflicting';
  complete: boolean;
  diff?: { files: number; additions: number; deletions: number };
  is_draft?: boolean;
  merged_at?: string;
  closed_at?: string;
  queue_position?: number;
  priority?: boolean;
  review_size?: ReviewSize;
  parent_pull_number?: number;
  parent_base_moved?: boolean;
  run_count: number;
  run_counts: { hosted: number; cli: number; subagent: number; manual: number };
  attempt_count: number;
  recent_runs: ReviewRunSummary[];
  latest_attempts: ReviewAttemptSummary[];
}
export interface ReviewFindingRoute {
  id: string;
  target_pull_number: number;
  revision: number;
  state: 'active' | 'superseded';
  disposition: 'unadjudicated' | 'accepted' | 'rejected' | 'deferred';
  reason: string;
  actor: string;
  decided_at: string;
  fix_sha: string;
  proof_note: string;
  fixed_at: string;
}
export interface ReviewOperationalProof {
  digest: string;
  note: string;
  actor_id: string;
  recorded_at: string;
}
export interface ReviewFinding {
  operational_proof?: ReviewOperationalProof;
  route?: ReviewFindingRoute;
  source_finding_id: string;
  title: string;
  detail: string;
  severity: 'info' | 'low' | 'medium' | 'high' | 'critical' | 'unknown';
  disposition: 'unadjudicated' | 'accepted' | 'routed' | 'rejected' | 'deferred';
  decision_reason: string;
  actor: string;
  decided_at: string;
  fix_sha: string;
  proof_note: string;
  resolved_at: string;
}
export interface ReviewSnapshot {
  project_id: string;
  revision: number;
  snapshot_id: string;
  source: string;
  observed_at: string;
  recorded_at: string;
}
export type ReviewQueueWindowView = 'active' | 'finished' | 'recent' | 'merged';
export interface ReviewQueue extends ReviewSnapshot, Page<ReviewPullSummary> {
  configured: boolean;
  head_position?: number;
}
export interface ReviewPull extends ReviewSnapshot {
  pull: ReviewPullSummary;
}
export interface HostedAttemptDiagnostic {
  attempt_id: string;
  pull_number: number;
  head_sha: string;
  state: 'not_observed' | 'check_observed' | 'result_unavailable' | 'abandoned_locally' | 'closed_by_administrator';
  check_state?: 'active_when_observed' | 'check_finished';
  check_observed_at?: string;
}
export interface ReviewAttemptHistoryItem extends ReviewAttemptSummary {
  source: string;
}
export interface ReviewAttempts extends ReviewSnapshot, Page<ReviewAttemptHistoryItem> {}
export interface ReviewRunOptions extends PageOptions {
  snapshot?: string;
  view?: 'timeline';
}
export interface ReviewRuns extends ReviewSnapshot, Page<ReviewRunSummary> {}
export interface ReviewRunDetail extends ReviewSnapshot {
  pull_number: number;
  run: ReviewRunSummary;
  findings: ReviewFinding[];
}

export interface ReviewAnchor {
  repository_id: number;
  repository: string;
  pull_number: number;
  parent_pull_number: number;
  candidate_sha: string;
  base_sha: string;
  parent_sha: string;
  merge_base_sha: string;
  patch_sha256: string;
  base_ref: string;
  observed_at: string;
}
export interface ReviewPolicyAssessmentChannel {
  rounds_configured?: boolean;
  rounds_complete?: boolean;
  channel: 'cli' | 'hosted';
  covered: boolean;
  pending: boolean;
}
export interface ReviewPolicyAssessment {
  source_obligations_pending?: number;
  incoming_routes_pending?: number;
  incoming_routes_capacity?: boolean;
  reason?: string;
  project_id: string;
  evidence_id: string;
  anchor: ReviewAnchor;
  source: 'captured_comparison';
  policy_revision: number;
  evaluated_at: string;
  state: 'sufficient' | 'held' | 'unconfigured';
  channels: ReviewPolicyAssessmentChannel[];
}

export interface Presentation {
  project_id: string;
  revision: number;
  name: string;
  brand_name: string;
  tagline: string;
  headings: Partial<Record<import('./presentation').HeadingKey, string>>;
  theme: Partial<Record<import('./presentation').ThemeToken, string>>;
  updated_at: string;
  review_groups?: { title: string; pull_numbers: number[] }[];
  worker_order?: string[];
  suggested_max_pr_files?: number;
}
export interface PresentationSnapshot {
  presentation: Presentation;
  event_cursor: string;
}
export interface PresentationRevision {
  revision: number;
  actor_id: string;
  created_at: string;
  state: Presentation;
}
export interface ProjectMetadataEvent {
  event_type: import('./project-event-types').ProjectEventType;
  resource_id: string;
  revision: number;
  event_cursor: string;
}
export interface ProjectMetadataPage {
  items: ProjectMetadataEvent[];
  event_cursor: string;
  has_more: boolean;
}

export interface WorkerPrimary {
  worker_id: string;
  revision: number;
  job_id: string;
}
export interface WorkerPrimaryHistoryEntry extends WorkerPrimary {
  actor_id: string;
  actor_worker_id: string;
  reason: 'selected' | 'cleared' | 'job_reassigned';
  created_at: string;
}
export interface WorkerPause {
  worker_id: string;
  revision: number;
  paused: boolean;
  reason: string;
}
export interface WorkerPauseHistoryEntry extends WorkerPause {
  actor_id: string;
  actor_worker_id: string;
  created_at: string;
}
export type NoteKind = 'reminder' | 'source';
export type NoteStatus = 'pending' | 'consumed' | 'dismissed';
export interface NoteOptions extends PageOptions {
  worker_id?: string;
  job_id?: string;
  phase?: string;
  kind?: NoteKind;
  status?: NoteStatus | 'all';
  include_assigned_jobs?: boolean;
}
export type SearchKind = 'job' | 'note' | 'finding';
export type { SearchItem, SearchResults, JobChange, JobChanges } from './generated/api-types';
