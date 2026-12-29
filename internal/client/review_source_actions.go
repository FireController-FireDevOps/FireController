package client

func sourceHoldAction(state, reason string) string {
	if state != "held" {
		return ""
	}
	switch reason {
	case "default_base_changed":
		return "This comparison has no selected unmerged parent, but the PR targets a branch other than the repository default. Check the PR base and current default branch; reconcile/retarget the PR as authorized, then refresh its current head with a new key. This is a PR comparison hold, not an identity or dashboard-refresh failure."
	case "parent_moved":
		return "The published comparison does not match the selected parent head. Check the base branch and the effective settings.review.base_repair value first. In hold mode, automatic repair is disabled. However, automatic base repair is not implemented even in on mode; changing the setting cannot resolve this hold. If the PR already contains the selected parent head and GitHub still shows a stale base, an authorized owner can reapply the same base once (gh pr edit PR --base CURRENT_BASE_REF). If the parent head is missing, follow the project’s authorization and active-review rules for updating the branch. Refresh the published comparison with a new key. A refresh does not authorize a push."
	case "target_changed":
		return "The PR state or head differs from the requested comparison. Read the current queue/source facts and refresh the intended current open head with a new key."
	case "parent_unavailable", "parent_identity_changed":
		return "The configured parent is unavailable or no longer matches. Check the intended stack and repository configuration before refreshing the comparison."
	case "observation_incomplete", "provider_unavailable":
		return "The provider comparison could not be completed. Check automatic-observation health and retry the intended refresh later with a new key; the original held operation stays retained."
	default:
		return "Read the retained hold reason and current project review configuration before retrying. Preserve the original operation/key for recovery; a held result does not establish readiness."
	}
}
