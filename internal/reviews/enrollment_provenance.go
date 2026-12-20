package reviews

// An exact provider/import observation may inform new enrollment defaults but
// never supplies authority for review, CI or merge. The version's observation
// event keeps this provenance separate from display-only diff inheritance.
func enrollmentObservedFileCount(pull PullInput) int64 {
	if pull.State != "open" || pull.HeadSHA == "" || pull.BaseSHA == "" || pull.BaseRef == "" ||
		!validSHA(pull.HeadSHA) || !validSHA(pull.BaseSHA) ||
		pull.Diff == nil || pull.Diff.Files < 1 || pull.Diff.Files > 100 {
		return 0
	}
	return pull.Diff.Files
}

func retainEnrollmentFileCount(counts map[int64]int64, pull, count int64) {
	if len(counts) < 100 && count > 0 {
		counts[pull] = count
	}
}
