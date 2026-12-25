package instancehealth

import "strings"

// phoneTitles says in plain words what is wrong, for every kind of issue.
var phoneTitles = map[string]string{
	"backup_local":           "Local backup late or failing",
	"backup_offsite":         "Offsite backup late or failing",
	"restore_proof":          "Backup restore test failing",
	"unclean_restart":        "FireController keeps restarting badly",
	"disk_low":               "Server disk nearly full",
	"memory_high":            "Server memory nearly full",
	"overload":               "Server overloaded",
	"deploy_wait":            "Deploy stuck waiting",
	"controller_fault":       "Agent reported a FireController fault",
	"wake_failed":            "Agent can't be woken",
	"wake_stuck":             "Agent not waking up",
	"worker_startup_missing": "New agent didn't start",
	"stuck_review_operation": "Code review stuck",
	"review_blocked":         "Code review blocked",
	"job_blocked":            "Job waiting on someone",
	"job_quiet":              "Job has gone quiet",
	chatLimitKind:            "CodeRabbit chat limit reached",
	computerQuietKind:        "Computer not responding",
	ciReadKind:               "Can't read PR checks from GitHub",
	branchCIKind:             "Checks failing on a shared branch",
	contactMissingKind:       "Project has no coordinator",
	ciPassedKind:             "Coordinator passed a PR's checks",
}

// overloadTitles are the overload subjects that are not the server's own load.
var overloadTitles = map[string]string{
	"webhooks":         "GitHub updates refused",
	githubLimitSubject: "GitHub request limit reached",
}

// phoneTitle never shows the raw kind. The alert's body and its issue do.
func phoneTitle(issue Issue) string {
	title := phoneTitles[issue.Kind]
	if title == "" {
		title = "FireController needs attention"
	}
	switch issue.Kind {
	case "overload":
		if own := overloadTitles[issue.Subject]; own != "" {
			title = own
		}
	case "backup_offsite":
		if issue.Subject == keyCopySubject {
			title = "Backup key copy late or failing"
		} else if issue.Subject != "" {
			title += ": " + issue.Subject // the label its operator chose
		}
	case computerQuietKind:
		title += ": " + issue.Subject
	case chatLimitKind:
		// The subject is the account, then when it met the limit.
		title += ": " + issue.Subject[:max(0, strings.LastIndex(issue.Subject, " "))]
	}
	if issue.State == "resolved" {
		title = "Cleared: " + title
	}
	return title
}
