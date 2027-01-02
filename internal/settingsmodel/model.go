// Package settingsmodel defines the public descriptors for typed operator settings.
package settingsmodel

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
)

const (
	Prefix      = "settings."
	AutoRestack = Prefix + "review.auto_restack"
	// IntegrationBranch names the branch every open PR's head must reach.
	IntegrationBranch = Prefix + "review.integration_branch"
	// IntegrationReport names a workflow on the integration branch that
	// reports whether the branch contains a PR head.
	IntegrationReport = Prefix + "review.integration_report_workflow"
	// FullCIWorkflow, FullCILabel and FullCIStatus together start a PR's
	// full CI once its reviews close; see docs/review-source.md#full-ci-on-review-close.
	FullCIWorkflow = Prefix + "review.full_ci_workflow"
	FullCILabel    = Prefix + "review.full_ci_label"
	FullCIStatus   = Prefix + "review.full_ci_status"
	// FullCIMore lists further workflow, label and status sets, as JSON.
	FullCIMore = Prefix + "review.full_ci_more"
	// FullCIStackDepth limits full CI on review close to the first PRs of
	// each stack; 0 means every depth.
	FullCIStackDepth = Prefix + "review.full_ci_stack_depth"
	HostedDispatch   = Prefix + "review.hosted_dispatch"
	CLIDispatch      = Prefix + "review.cli_dispatch"
	On               = "on"
	Off              = "off"
	Hold             = "hold"
	Quiet            = "quiet"
	CoordinatorFeed  = Prefix + "coordinator.feed"

	JobQuietTimeout      = Prefix + "jobs.quiet_timeout_seconds"
	WorkerRetirementIdle = Prefix + "workers.retirement_idle_seconds"
	WorkerLaunchDeadline = Prefix + "workers.launch_deadline_seconds"
	ComputerSteps        = Prefix + "workers.computer_steps"
	ReportOnly           = "report"
	Act                  = "act"

	// Review provider writes and cadence.
	SummaryPosts     = Prefix + "review.summary_posts"
	BaseRepair       = Prefix + "review.base_repair"
	PollOpenSeconds  = Prefix + "review.poll_open_seconds"
	PollCISeconds    = Prefix + "review.poll_ci_seconds"
	PlanRescan       = Prefix + "review.plan_rescan_seconds"
	CLIPrepare       = Prefix + "review.cli_prepare_seconds"
	HostedPrepare    = Prefix + "review.hosted_prepare_seconds"
	DispatchBudget   = Prefix + "review.dispatch_seconds"
	GitFetchBudget   = Prefix + "review.git_fetch_seconds"
	CLISlots         = Prefix + "review.cli_slots"
	CaptureDays      = Prefix + "retention.capture_days"
	DecisionDays     = Prefix + "retention.decision_days"
	DiskWarnPercent  = Prefix + "health.disk_warn_percent"
	DiskCritPercent  = Prefix + "health.disk_critical_percent"
	MemoryPercent    = Prefix + "health.memory_warn_percent"
	StuckSeconds     = Prefix + "health.stuck_work_seconds"
	HostedStuck      = Prefix + "health.hosted_stuck_seconds"
	RestoreProofDays = Prefix + "health.restore_proof_max_age_days"
	ReminderFirst    = Prefix + "inbox.reminder_first_seconds"
	ReminderSecond   = Prefix + "inbox.reminder_second_seconds"
	FrictionDays     = Prefix + "inbox.friction_review_days"
	// Days the handwritten top of the Project page may go untouched.
	ProjectReviewDays = Prefix + "inbox.project_review_days"

	// Settings kept in their own revisioned records. Running review work pins
	// those records by revision, so the registry reads and writes them there.
	ReviewPaused     = Prefix + "review.paused"
	ReviewMode       = Prefix + "review.mode"
	ReviewQueueSort  = Prefix + "review.queue_sort"
	ReviewChannels   = Prefix + "review.channels"
	AutomaticHosted  = Prefix + "review.automatic_hosted"
	AutomaticCLI     = Prefix + "review.automatic_cli"
	RequiredChannels = Prefix + "review.required_channels"
	MaxReviewFiles   = Prefix + "review.max_files"
	BlockOnIncoming  = Prefix + "review.block_on_incoming_findings"
	RoundDefaults    = Prefix + "review.round_defaults"
	RoundSizeTiers   = Prefix + "review.round_size_tiers"
	WatchedBranches  = Prefix + "ci.watched_branches"
	AutoEnroll       = Prefix + "review.auto_enroll_authors"
	OperationsHome   = Prefix + "health.operations_home"
	Operators        = Prefix + "health.operators"
	PagePictures     = Prefix + "pages.pictures"

	// Stores that keep a setting outside the variable history.
	StoreExecution  = "review_execution"
	StoreSchedule   = "review_scheduling"
	StorePolicy     = "review_policy"
	StoreBranches   = "watched_branches"
	StoreHealth     = "instance_health"
	StoreAutoEnroll = "review_auto_enroll"

	RoutineWakeIntervalPrefix = Prefix + "wake.routine_interval_seconds."
	RoutineWakeDefaultSeconds = 900
	RoutineWakeMaxSeconds     = 24 * 60 * 60

	// The separator was never valid in an opaque variable key. Legacy
	// variables with a settings. prefix therefore cannot become settings.
	storagePrefix = Prefix + ":"
)

// InstanceAdministrator is the write authority of a setting that only an
// instance administrator may change.
const InstanceAdministrator = "instance_admin"

type Descriptor struct {
	Key               string            `json:"key"`
	Type              string            `json:"type"`
	ReadAuthority     string            `json:"read_authority"`
	WriteAuthority    map[string]string `json:"write_authority"`
	Description       string            `json:"description"`
	Default           string            `json:"default"`
	Values            []string          `json:"values"`
	Scopes            []string          `json:"scopes"`
	Effect            string            `json:"effect"`
	EffectBoundary    string            `json:"effect_boundary"`
	InstanceOffVeto   bool              `json:"instance_off_veto"`
	InstanceVetoValue string            `json:"instance_veto_value,omitempty"`
	RestartRequired   bool              `json:"restart_required"`
	WorkerID          string            `json:"worker_id,omitempty"`
	// Integer settings carry their inclusive bounds and unit.
	Minimum *int   `json:"minimum,omitempty"`
	Maximum *int   `json:"maximum,omitempty"`
	Unit    string `json:"unit,omitempty"`
	// Store names the record that keeps a setting outside the variable
	// history. Its revision is that record's revision, shared by its keys.
	Store string `json:"store,omitempty"`
}

// MaxTextBytes bounds a text setting that has its own Store. The ordinary
// store keeps at most opvarsmodel.MaxValueBytes.
const MaxTextBytes = 2048

var (
	bothScopes    = []string{"instance", "project"}
	projectScope  = []string{"project"}
	instanceScope = []string{"instance"}
)

// spec is one registry row. A stop value of off or hold is an instance veto.
type spec struct {
	key, description, boundary, def string
	values                          []string
	scopes                          []string
	stop                            string
	min, max                        int
	unit                            string
	// text marks a free-form value its store validates; store names its
	// record; write lowers project writes to project_write, for settings that
	// only tune work and are easily put back. Stop switches, automatic pushes,
	// CI wiring, access and spending stay with a project manager.
	text         bool
	store, write string
}

const day = 24 * 60 * 60

// workflowFile is a workflow file name directly in .github/workflows.
var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}\.ya?ml$`)

// registry is the one list of operator settings, in display order.
var registry = []spec{
	{key: AutoRestack, description: "Automatically restack stacked review PRs.", boundary: "before_automatic_branch_push", def: Off, values: []string{On, Off}, scopes: bothScopes, stop: Off},
	{key: IntegrationBranch, description: "Branch that must contain every queued PR's head, for example develop. While auto-restack is on, a PR head the branch lacks is merged into it once the head's own Actions CI is green, and a conflict reaches the PR's review owner. Empty turns this off.", boundary: "before_automatic_branch_push", def: "", text: true, scopes: projectScope},
	{key: IntegrationReport, description: "Workflow file on the integration branch, for example contains-head.yml, that reports whether the branch contains a PR head. FireController starts it on the integration branch with input pull set to the PR number when it first sees a queued PR's new head, so the report never waits for the branch to move. Needs actions: write. Empty turns this off.", boundary: "before_automatic_branch_push", def: "", text: true, scopes: projectScope},
	{key: FullCIWorkflow, description: "Workflow file, for example ci.yml. When reviews close, FireController labels the PR and reruns the run that reported pending. Include base-<sha> in the run name or link the status to the run and name its test merge as merge <sha>. Use full commit IDs. Set the label and status too. Empty turns this off.", boundary: "before_full_ci_rerun", def: "", text: true, scopes: projectScope},
	{key: FullCILabel, description: "PR label that asks the project's CI for its full checks, for example full-ci. FireController adds it before the rerun and removes it once the head's full-CI status is no longer pending, so later pushes start quick again. Empty turns this off.", boundary: "before_full_ci_rerun", def: "", text: true, scopes: projectScope},
	{key: FullCIStatus, description: "Commit status context the project's CI sets on a PR head: pending after quick checks only, success or failure after the full checks, for example Full CI. Empty turns this off.", boundary: "before_full_ci_rerun", def: "", text: true, scopes: projectScope},
	{key: FullCIMore, description: "More full-CI sets beside the one the three settings above name, as JSON, for example [{\"workflow\":\"smoke.yml\",\"label\":\"run-smoke\",\"status\":\"Smoke\"}]. Each works the same way on its own: when a queued PR's reviews close while the head's status is pending, FireController adds that label and reruns that workflow. As many sets as fit in 240 bytes, usually up to three, with labels and statuses distinct from each other and from the first set. Empty means none.", boundary: "before_full_ci_rerun", def: "", text: true, scopes: projectScope},
	{key: FullCIStackDepth, description: "Start full CI on review close only for the first this many PRs of each stack, counting the PR based on the delivery branch as 1. A deeper PR whose reviews closed waits for its place: once PRs below it merge and it moves up, its full run starts by itself. 0 means every depth.", boundary: "before_full_ci_rerun", def: "0", scopes: projectScope, min: 0, max: 100, unit: "PRs", write: "project_write"},
	{key: CLIDispatch, description: "Admit new CLI provider processes.", boundary: "before_cli_process_launch", def: On, values: []string{On, Hold}, scopes: bothScopes, stop: Hold},
	{key: HostedDispatch, description: "Admit new Hosted allowance queries and review posts.", boundary: "before_hosted_allowance_query_or_review_post", def: On, values: []string{On, Hold}, scopes: bothScopes, stop: Hold},
	{key: SummaryPosts, description: "Post review summaries to GitHub. Hold keeps finished summaries queued until released.", boundary: "before_review_summary_post", def: On, values: []string{On, Hold}, scopes: bothScopes, stop: Hold},
	{key: BaseRepair, description: "Reapply a PR's own base branch when GitHub's recorded base commit is stale. Hold leaves the PR held for its owner.", boundary: "before_pull_base_repair", def: On, values: []string{On, Hold}, scopes: bothScopes, stop: Hold},
	{key: PollOpenSeconds, description: "Seconds between metadata polls of an open PR. With signed webhooks the poll is a fallback of at least 600 seconds.", boundary: "next_pull_poll", def: "60", scopes: bothScopes, min: 10, max: day, unit: "seconds", write: "project_write"},
	{key: PollCISeconds, description: "Seconds between CI polls of an open PR. With signed webhooks the poll is a fallback of at least 900 seconds.", boundary: "next_ci_poll", def: "300", scopes: bothScopes, min: 10, max: day, unit: "seconds", write: "project_write"},
	{key: PlanRescan, description: "Seconds between idle review planning passes. State changes still wake planning at once.", boundary: "next_idle_planning_pass", def: "15", scopes: instanceScope, min: 1, max: 300, unit: "seconds"},
	{key: CLIPrepare, description: "Seconds a CLI review may spend preparing its source before it is retried.", boundary: "before_cli_preparation", def: "120", scopes: bothScopes, min: 30, max: 3600, unit: "seconds", write: "project_write"},
	{key: HostedPrepare, description: "Seconds a Hosted review may spend preparing its source before it is retried.", boundary: "before_hosted_preparation", def: "300", scopes: bothScopes, min: 30, max: 3600, unit: "seconds", write: "project_write"},
	{key: DispatchBudget, description: "Seconds one review may run once it is dispatched. A CLI review still running then is stopped. A Hosted dispatch gets at most 1200.", boundary: "before_review_dispatch", def: "2400", scopes: bothScopes, min: 60, max: 4 * 3600, unit: "seconds", write: "project_write"},
	{key: GitFetchBudget, description: "Seconds one review workspace Git fetch may take.", boundary: "before_workspace_fetch", def: "60", scopes: bothScopes, min: 10, max: 1800, unit: "seconds", write: "project_write"},
	{key: CLISlots, description: "Most CLI reviews the instance runs at once, across all logins.", boundary: "before_cli_admission", def: "4", scopes: instanceScope, min: 1, max: 16, unit: "count"},
	// Backups refuse a capture released before 30 days, so the setting can only keep them longer.
	{key: CaptureDays, description: "Days a finished review capture is kept before it is released.", boundary: "next_capture_prune", def: "30", scopes: instanceScope, min: 30, max: 3650, unit: "days"},
	{key: DecisionDays, description: "Days review selection decisions are kept. The newest 256 per project and channel are always kept.", boundary: "next_decision_prune", def: "7", scopes: instanceScope, min: 1, max: 3650, unit: "days"},
	{key: DiskWarnPercent, description: "Free data-volume percent below which health warns.", boundary: "next_health_check", def: "25", scopes: instanceScope, min: 1, max: 50, unit: "percent"},
	{key: DiskCritPercent, description: "Free data-volume percent below which health is critical.", boundary: "next_health_check", def: "15", scopes: instanceScope, min: 1, max: 50, unit: "percent"},
	{key: MemoryPercent, description: "Memory use, as a percent of the controller's limit, that warns after three checks.", boundary: "next_health_check", def: "85", scopes: instanceScope, min: 50, max: 99, unit: "percent"},
	{key: StuckSeconds, description: "Seconds before queued review work with no progress is reported as stuck.", boundary: "next_health_check", def: "7200", scopes: instanceScope, min: 600, max: 7 * day, unit: "seconds"},
	{key: HostedStuck, description: "Seconds before a running Hosted review with no progress is reported as stuck.", boundary: "next_health_check", def: "3600", scopes: instanceScope, min: 600, max: 7 * day, unit: "seconds"},
	{key: RestoreProofDays, description: "Days before a missing weekly restore proof raises a health issue.", boundary: "next_health_check", def: "8", scopes: instanceScope, min: 1, max: 60, unit: "days"},
	{key: ReminderFirst, description: "Seconds before an unanswered owned condition or pending inbox gets its first reminder.", boundary: "next_reminder_check", def: "3600", scopes: bothScopes, min: 300, max: 7 * day, unit: "seconds"},
	{key: ReminderSecond, description: "Seconds before the second and later reminders.", boundary: "next_reminder_check", def: "14400", scopes: bothScopes, min: 300, max: 7 * day, unit: "seconds"},
	{key: FrictionDays, description: "Days between inbox reminders to the project coordinator to review open mistakes log entries (notes with phase friction). The reminder wakes nobody. 0 turns it off.", boundary: "next_health_check", def: "7", scopes: bothScopes, min: 0, max: 90, unit: "days"},
	{key: ProjectReviewDays, description: "Days the goal, big pieces of work and areas on the Project page can go without an update before the project coordinator gets an inbox reminder to look them over. The reminder wakes nobody. 0 turns it off.", boundary: "next_health_check", def: "14", scopes: bothScopes, min: 0, max: 90, unit: "days"},
	{key: JobQuietTimeout, description: "Seconds before an active job without a blocker is quiet.", boundary: "before_quiet_work_check", def: "14400", scopes: bothScopes, min: 1, max: 30 * day, unit: "seconds"},
	{key: WorkerRetirementIdle, description: "Seconds without an open job before an idle temporary worker can retire.", boundary: "next_temporary_worker_retirement", def: "86400", scopes: projectScope, min: 1, max: 365 * day, unit: "seconds"},
	{key: WorkerLaunchDeadline, description: "Seconds for a spawned worker to claim its wake and send its startup receipt.", boundary: "before_worker_launch_queued", def: "600", scopes: bothScopes, min: 1, max: 30 * day, unit: "seconds"},
	{key: ComputerSteps, description: "What FireController does when a computer that runs this project's agents gets short of memory. Report only tells the coordinator what it saw and would have done. Act also holds back new workers there and asks working chats to slow down or finish. It never stops anything itself.", boundary: "next_worker_launch_poll_or_computer_reading", def: ReportOnly, values: []string{ReportOnly, Act}, scopes: projectScope},
	{key: ReviewPaused, description: "Pause all review execution for the project. Running work settles.", boundary: "before_review_selection", def: Off, values: []string{Off, On}, scopes: projectScope, store: StoreExecution, write: "project_write"},
	{key: ReviewMode, description: "Review PRs one at a time in stack order (stacked) or each on its own (independent).", boundary: "before_review_selection", def: "independent", values: []string{"independent", "stacked"}, scopes: projectScope, store: StoreExecution, write: "project_write"},
	{key: ReviewQueueSort, description: "Order the review queue automatically or keep the saved order.", boundary: "before_review_selection", def: "auto", values: []string{"auto", "manual"}, scopes: projectScope, store: StoreExecution, write: "project_write"},
	{key: ReviewChannels, description: "Review channels the project runs, comma separated: cli, hosted.", boundary: "before_review_selection", def: "cli,hosted", text: true, scopes: projectScope, store: StoreExecution, write: "project_write"},
	{key: AutomaticHosted, description: "Start Hosted reviews automatically. Turning it on records you and your worker as the authorizer.", boundary: "before_automatic_review_request", def: Off, values: []string{Off, On}, scopes: projectScope, store: StoreSchedule, write: "project_write"},
	{key: AutomaticCLI, description: "Start CLI reviews automatically. Turning it on records you and your worker as the authorizer.", boundary: "before_automatic_review_request", def: Off, values: []string{Off, On}, scopes: projectScope, store: StoreSchedule, write: "project_write"},
	{key: RequiredChannels, description: "Review channels a PR needs before it counts as reviewed, comma separated: cli, hosted. Set this first; the other policy settings need it.", boundary: "next_policy_assessment", def: "", text: true, scopes: projectScope, store: StorePolicy, write: "project_write"},
	{key: MaxReviewFiles, description: "Most changed files a PR may have for review; 0 means no limit.", boundary: "before_review_request", def: "0", scopes: projectScope, min: 0, max: 100000, unit: "count", store: StorePolicy, write: "project_write"},
	{key: BlockOnIncoming, description: "Hold new reviews of a PR while it has incoming findings to decide.", boundary: "before_review_selection", def: Off, values: []string{Off, On}, scopes: projectScope, store: StorePolicy, write: "project_write"},
	{key: RoundDefaults, description: "Fixed round limits for new PRs as JSON, for example {\"hosted\":{\"minimum\":1,\"maximum\":2},\"cli\":{\"minimum\":1,\"maximum\":3}}. Replaces round size tiers.", boundary: "next_pr_enrollment", def: "", text: true, scopes: projectScope, store: StorePolicy, write: "project_write"},
	{key: RoundSizeTiers, description: "Three file-count tiers that set new PRs' rounds, as JSON. Replaces fixed round limits. Unset uses the built-in tiers.", boundary: "next_pr_enrollment", def: "", text: true, scopes: projectScope, store: StorePolicy, write: "project_write"},
	{key: AutoEnroll, description: "Add open PRs by these GitHub accounts to the end of the review queue with the given review rounds, as JSON, for example [{\"author_id\":12345678,\"login\":\"deps-bot[bot]\",\"rounds\":{\"cli\":{\"closed\":true},\"hosted\":{\"closed\":true}}}]. Matches the account id only. Turning it on adds matching open PRs and records you and your worker as the authorizer. Empty turns it off.", boundary: "next_auto_enroll_pass", def: "", text: true, scopes: projectScope, store: StoreAutoEnroll, write: "project_write"},
	{key: WatchedBranches, description: "Branches whose CI failures raise an alert, comma separated (at most ten).", boundary: "next_branch_ci_check", def: "", text: true, scopes: projectScope, store: StoreBranches, write: "project_write"},
	{key: OperationsHome, description: "Project that receives instance health issues. Changing it clears the operators.", boundary: "next_health_issue", def: "", text: true, scopes: instanceScope, store: StoreHealth},
	{key: Operators, description: "Workers in the operations home project who are told when FireController itself has a problem, such as a failed backup or a full disk, comma separated (at most 16).", boundary: "next_health_issue", def: "", text: true, scopes: instanceScope, store: StoreHealth},
	{key: CoordinatorFeed, description: "Send watched branch CI failures and verified queued PR merges to the project coordinator. Quiet delivers merges to the inbox without a wake; a red branch still wakes.", boundary: "before_coordinator_notice_publication", def: Off, values: []string{Off, On, Quiet}, scopes: projectScope},
	{key: PagePictures, description: "Let agents take pictures of FireController's own pages they can already read. Mainly for working on those pages; needs the page picture service.", boundary: "before_page_picture", def: Off, values: []string{Off, On}, scopes: instanceScope},
}

func (s spec) descriptor() Descriptor {
	write := map[string]string{}
	for _, scope := range s.scopes {
		switch {
		case s.key == OperationsHome:
			// It decides which project's managers may change the rest.
			write[scope] = InstanceAdministrator
		case scope == "instance":
			write[scope] = "operations_manager"
		case s.write != "":
			write[scope] = s.write
		default:
			write[scope] = "project_admin"
		}
	}
	d := Descriptor{
		Key: s.key, Description: s.description, Default: s.def, Scopes: slices.Clone(s.scopes),
		ReadAuthority: "project_read", WriteAuthority: write, Effect: "live", EffectBoundary: s.boundary, Store: s.store,
	}
	if s.text {
		d.Type, d.Values = "text", []string{}
		return d
	}
	if s.unit != "" {
		minimum, maximum := s.min, s.max
		d.Type, d.Values, d.Minimum, d.Maximum, d.Unit = "integer", []string{}, &minimum, &maximum, s.unit
		return d
	}
	d.Type, d.Values = "enum", slices.Clone(s.values)
	if s.stop != "" && slices.Contains(s.scopes, "instance") {
		d.InstanceOffVeto, d.InstanceVetoValue = s.stop == Off, s.stop
	}
	return d
}

// ReviewSettings lists the shared review dispatch descriptors.
func ReviewSettings() []Descriptor {
	out := []Descriptor{}
	for _, key := range []string{AutoRestack, CLIDispatch, HostedDispatch} {
		setting, _ := Lookup(key)
		out = append(out, setting)
	}
	return out
}

// Settings lists the finite registry. Worker-specific settings are looked up by key.
func Settings() []Descriptor {
	out := make([]Descriptor, 0, len(registry))
	for _, s := range registry {
		out = append(out, s.descriptor())
	}
	return out
}

func Lookup(key string) (Descriptor, bool) {
	for _, s := range registry {
		if s.key == key {
			return s.descriptor(), true
		}
	}
	worker, found := strings.CutPrefix(key, RoutineWakeIntervalPrefix)
	id, validPrefix := strings.CutPrefix(worker, "worker_")
	if found && validPrefix && len(id) == 32 && strings.Trim(id, "0123456789abcdef") == "" {
		d := spec{key: key, description: "Minimum seconds between automatic routine wakes for this worker (0 disables the minimum).",
			boundary: "before_automatic_routine_wake", def: strconv.Itoa(RoutineWakeDefaultSeconds), scopes: projectScope,
			min: 0, max: RoutineWakeMaxSeconds, unit: "seconds"}.descriptor()
		d.WorkerID = worker
		return d, true
	}
	return Descriptor{}, false
}

func (d Descriptor) ValidValue(value string) bool {
	if d.Type == "integer" {
		n, err := strconv.Atoi(value)
		return err == nil && d.Minimum != nil && d.Maximum != nil && n >= *d.Minimum && n <= *d.Maximum && strconv.Itoa(n) == value
	}
	if d.Key == IntegrationBranch && value != "" && !gitref.ValidBranchName(value) {
		return false
	}
	if d.Key == IntegrationReport && value != "" && !workflowFile.MatchString(value) {
		return false
	}
	if d.Key == FullCIWorkflow && value != "" && !workflowFile.MatchString(value) {
		return false
	}
	if (d.Key == FullCILabel || d.Key == FullCIStatus) && value != "" && !validFullCIName(value) {
		return false
	}
	if d.Key == FullCIMore && value != "" {
		if _, err := ParseFullCISets(value); err != nil {
			return false
		}
	}
	if d.Key == AutoEnroll && value != "" {
		if _, err := ParseAutoEnrollRules(value); err != nil {
			return false
		}
	}
	if d.Type == "text" {
		limit := MaxTextBytes
		if d.Store == "" {
			limit = opvarsmodel.MaxValueBytes
		}
		jsonList := d.Key == FullCIMore || d.Key == AutoEnroll
		return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
			// The strict list parsers above validate these three JSON
			// whitespace characters outside strings. Keep all other
			// literal controls forbidden, including in ordinary text.
			return unicode.IsControl(r) && !(jsonList && (r == '\t' || r == '\r' || r == '\n'))
		})
	}
	return slices.Contains(d.Values, value)
}
func (d Descriptor) ValidScope(scope string) bool { return slices.Contains(d.Scopes, scope) }

func (d Descriptor) StorageKey() string { return storagePrefix + strings.TrimPrefix(d.Key, Prefix) }

func RoutineWakeStoragePrefix() string {
	return storagePrefix + strings.TrimPrefix(RoutineWakeIntervalPrefix, Prefix)
}

func StoredDescriptor(key string) (Descriptor, bool) {
	suffix, found := strings.CutPrefix(key, storagePrefix)
	if !found {
		return Descriptor{}, false
	}
	return Lookup(Prefix + suffix)
}

type ScopeValue struct {
	Value    string `json:"value,omitempty"`
	Revision int64  `json:"revision"`
}

type Detail struct {
	Descriptor Descriptor `json:"descriptor"`
	Value      string     `json:"value"`
	Scope      string     `json:"scope"`
	Vetoed     bool       `json:"vetoed"`
	Instance   ScopeValue `json:"instance"`
	Project    ScopeValue `json:"project"`
	// Notice explains a stored value that is not taking effect.
	Notice string `json:"notice,omitempty"`
}

type SetRequest struct {
	Scope            string `json:"scope"`
	Value            string `json:"value"`
	ExpectedRevision *int64 `json:"expected_revision"`
}

type Catalog struct {
	Settings []Descriptor `json:"settings"`
}

type ResetRequest struct {
	Scope            string `json:"scope"`
	ExpectedRevision *int64 `json:"expected_revision"`
}
