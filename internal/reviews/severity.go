package reviews

import "strings"

// CorrectSeverity applies an optional override without changing the captured finding.
func CorrectSeverity(originalMajor bool, current, why *string, next, reason, decision string) error {
	if next == "" && reason == "" {
		return nil
	}
	if !oneOf(next, "high", "medium", "low", "info") || !nativeAdjudicationText(reason, 2048, false) {
		return validationError("Use high, medium, low or info and a bounded severity reason.")
	}
	if next == *current && reason == "" {
		return nil
	}
	if next != "high" && (*current == "high" || originalMajor) && (strings.TrimSpace(reason) == "" || strings.EqualFold(strings.TrimSpace(reason), strings.TrimSpace(decision))) {
		return validationError("Explain separately why this finding is not major.")
	}
	*current, *why = next, reason
	return nil
}

func (f Finding) sourceSeverity() string {
	if f.OriginalSeverity != "" {
		return f.OriginalSeverity
	}
	return f.Severity
}
func (f Finding) Correction() string {
	if f.OriginalSeverity != "" {
		return f.Severity
	}
	return ""
}
func (f *Finding) ApplySeverity(severity, reason string) {
	f.Severity, f.OriginalSeverity, f.SeverityReason = f.sourceSeverity(), "", reason
	if severity != "" {
		f.OriginalSeverity, f.Severity = f.Severity, severity
	}
}
