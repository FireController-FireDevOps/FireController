package reviewexec

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// HostedEvidenceMetadata binds a proven final capture to its provider inventory.
// It does not establish current coverage, policy sufficiency or readiness.
type HostedEvidenceMetadata struct {
	PublicationID     string                         `json:"publication_id"`
	ProviderAttemptID string                         `json:"provider_attempt_id"`
	TriggerCommentID  int64                          `json:"trigger_comment_id"`
	ReviewIDs         []int64                        `json:"review_ids"`
	ObservedBaseSHA   string                         `json:"observed_base_sha"`
	Sources           []HostedFindingSource          `json:"sources"`
	StandingSummary   *HostedStandingSummaryMetadata `json:"standing_summary,omitempty"`
	SubmittedReview   *HostedSubmittedReviewMetadata `json:"submitted_review,omitempty"`
}

// Submitted reviews retain the identities actually supplied by GitHub and
// CodeRabbit rather than inventing the optional batched-publication identities.
type HostedSubmittedReviewMetadata struct {
	ProviderRunID            string `json:"provider_run_id"`
	AcknowledgementCommentID int64  `json:"acknowledgement_comment_id"`
	// CheckRunID replaces the reply when CodeRabbit's own finished check run
	// on the exact head proved the review finished; exactly one is set.
	CheckRunID int64 `json:"check_run_id,omitempty"`
}

type HostedStandingSummaryMetadata struct {
	CommentID     int64  `json:"comment_id"`
	ProviderRunID string `json:"provider_run_id"`
	UpdatedAt     string `json:"updated_at"`
}

// Retained metadata is a closed, versioned-by-shape sum type. Applying the
// local decoder here also protects existing journal readers that use Unmarshal.
func (h *HostedEvidenceMetadata) UnmarshalJSON(data []byte) error {
	type wire HostedEvidenceMetadata
	var value wire
	if err := strictjson.Decode(data, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"publication_id", "provider_attempt_id", "trigger_comment_id", "review_ids", "observed_base_sha", "sources"} {
		raw, found := fields[key]
		if !found || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return strictjson.ErrSyntax
		}
	}
	*h = HostedEvidenceMetadata(value)
	return nil
}

type HostedFindingSource struct {
	SourceKey   string `json:"source_key"`
	Fingerprint string `json:"fingerprint"`
	Kind        string `json:"kind"`
	Side        string `json:"side"`
	ReviewID    int64  `json:"review_id"`
	CommentID   int64  `json:"comment_id"`
}

var hostedEvidenceUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var hostedEvidenceFingerprint = regexp.MustCompile(`^[a-f0-9]{24}$`)

func validateHostedEvidenceMetadata(h *HostedEvidenceMetadata, anchor Anchor, review reviewprovider.ParsedReview) error {
	if h == nil || h.TriggerCommentID <= 0 ||
		h.Sources == nil || len(h.Sources) != len(review.Findings) || len(h.Sources) > 100 || review.Outcome != "completed" || !review.Complete || len(review.ReviewedFiles) != 0 || review.ReportedFindings != int64(len(review.Findings)) ||
		!sha.MatchString(h.ObservedBaseSHA) || h.ObservedBaseSHA != anchor.ParentSHA && h.ObservedBaseSHA != anchor.MergeBaseSHA {
		return invalid()
	}
	if standing := h.StandingSummary; standing != nil {
		updated, err := time.Parse(time.RFC3339Nano, standing.UpdatedAt)
		if h.SubmittedReview != nil || h.PublicationID != "" || h.ProviderAttemptID != "" || h.ReviewIDs == nil || len(h.ReviewIDs) != 0 || review.Findings == nil || review.ReviewedFiles == nil || standing.CommentID <= 0 || standing.CommentID == h.TriggerCommentID || !hostedEvidenceUUID.MatchString(standing.ProviderRunID) || err != nil || updated.IsZero() {
			return invalid()
		}
		// A standing summary carries only PR-level architecture findings.
		fingerprints := make(map[string]bool, len(h.Sources))
		for index, source := range h.Sources {
			if !validHostedArchitectureSource(source, review.Findings[index], fingerprints) || source.ReviewID != 0 || source.CommentID != standing.CommentID || source.SourceKey != "hosted-summary:"+strconv.FormatInt(standing.CommentID, 10)+":"+source.Fingerprint {
				return invalid()
			}
		}
		return nil
	}
	if submitted := h.SubmittedReview; submitted != nil {
		if h.PublicationID != "" || h.ProviderAttemptID != "" || len(h.ReviewIDs) < 1 || len(h.ReviewIDs) > 2 || len(h.Sources) == 0 || !hostedEvidenceUUID.MatchString(submitted.ProviderRunID) || (submitted.AcknowledgementCommentID > 0) == (submitted.CheckRunID > 0) || submitted.AcknowledgementCommentID < 0 || submitted.CheckRunID < 0 || submitted.AcknowledgementCommentID == h.TriggerCommentID {
			return invalid()
		}
	} else {
		if !hostedEvidenceUUID.MatchString(h.PublicationID) || !hostedEvidenceUUID.MatchString(h.ProviderAttemptID) || len(h.ReviewIDs) < 1 || len(h.ReviewIDs) > 200 {
			return invalid()
		}
	}
	reviews := make(map[int64]bool, len(h.ReviewIDs))
	for _, id := range h.ReviewIDs {
		if id <= 0 || reviews[id] {
			return invalid()
		}
		reviews[id] = true
	}
	fingerprints := make(map[string]bool, len(h.Sources))
	split := h.SubmittedReview != nil && len(h.ReviewIDs) == 2
	var firstInline, firstOutside, latestOutside bool
	for index, source := range h.Sources {
		if source.Kind == hostedArchitectureKind {
			if !reviews[source.ReviewID] || !validHostedArchitectureSource(source, review.Findings[index], fingerprints) || source.CommentID != 0 || source.SourceKey != "hosted-review:"+strconv.FormatInt(source.ReviewID, 10)+":"+source.Kind+":"+source.Fingerprint {
				return invalid()
			}
			continue
		}
		if !reviews[source.ReviewID] || !hostedEvidenceFingerprint.MatchString(source.Fingerprint) || fingerprints[source.Fingerprint] || source.Side != "" && source.Side != "LEFT" && source.Side != "RIGHT" {
			return invalid()
		}
		fingerprints[source.Fingerprint] = true
		if split {
			switch {
			case source.Kind == "inline" && source.ReviewID == h.ReviewIDs[0]:
				firstInline = true
			case source.Kind == "outside_diff" && source.ReviewID == h.ReviewIDs[0]:
				firstOutside = true
			case source.Kind == "outside_diff" && source.ReviewID == h.ReviewIDs[1]:
				latestOutside = true
			case source.Kind == reviewprovider.HostedUnrecognisedKind:
				// Raw text may be any part of the split review.
				firstInline, firstOutside, latestOutside = true, true, true
			default:
				return invalid()
			}
		}
		finding := review.Findings[index]
		if source.Kind == reviewprovider.HostedUnrecognisedKind {
			if !validHostedUnrecognisedSource(source, finding) {
				return invalid()
			}
			continue
		}
		if finding.Path == "" {
			return invalid()
		}
		var key string
		switch source.Kind {
		case "inline":
			if source.CommentID <= 0 {
				return invalid()
			}
			key = "hosted-comment:" + strconv.FormatInt(source.CommentID, 10) + ":" + source.Fingerprint
		case "outside_diff", "duplicate", "additional", "minor":
			if source.CommentID != 0 || finding.StartLine <= 0 || finding.EndLine < finding.StartLine {
				return invalid()
			}
			key = "hosted-review:" + strconv.FormatInt(source.ReviewID, 10) + ":" + source.Kind + ":" + source.Fingerprint
		default:
			return invalid()
		}
		if source.SourceKey != key {
			return invalid()
		}
	}
	if split && (!firstInline || !firstOutside || !latestOutside) {
		return invalid()
	}
	return nil
}

// validateHostedEvidenceBinding checks retained posting facts in the caller's
// transaction; common evidence validation owns anchor and capability matching.
func validateHostedEvidenceBinding(a Attempt, o Operation, in ReviewEvidenceInput) error {
	if a.State != "active" && a.State != "uncertain" {
		return invalid()
	}
	return validateHostedEvidenceIdentity(a, o, in)
}

func validateHostedEvidenceIdentity(a Attempt, o Operation, in ReviewEvidenceInput) error {
	if o.Channel != "hosted" || in.Hosted == nil {
		return invalid()
	}
	intent, err := reviewprovider.HostedTriggerBody(reviewprovider.HostedTriggerIntent{OperationID: o.ID, AttemptID: a.ID, HeadSHA: o.HeadSHA})
	if err != nil || a.Intent != intent || a.ExternalID != strconv.FormatInt(in.Hosted.TriggerCommentID, 10) {
		return invalid()
	}
	return nil
}

// validHostedUnrecognisedSource accepts raw text of one inline comment, or of a
// review body with the location it states, if any. An inline comment keeps the
// key a proper reading gives it.
func validHostedUnrecognisedSource(source HostedFindingSource, finding reviewprovider.ParsedFinding) bool {
	if source.CommentID > 0 {
		return finding.Path != "" && source.SourceKey == "hosted-comment:"+strconv.FormatInt(source.CommentID, 10)+":"+source.Fingerprint
	}
	located := finding.Path != "" && finding.StartLine > 0 && finding.EndLine >= finding.StartLine
	unlocated := finding.Path == "" && finding.StartLine == 0 && finding.EndLine == 0
	return source.CommentID == 0 && source.Side == "" && (located || unlocated) &&
		source.SourceKey == "hosted-review:"+strconv.FormatInt(source.ReviewID, 10)+":"+source.Kind+":"+source.Fingerprint
}

// hostedArchitectureKind marks a PR-level CodeRabbit architecture finding: it
// has no file or line, and its fingerprint is its own text (#170, 12 Dec 2026).
const hostedArchitectureKind = "architecture"

func validHostedArchitectureSource(source HostedFindingSource, finding reviewprovider.ParsedFinding, fingerprints map[string]bool) bool {
	if source.Kind != hostedArchitectureKind || !hostedEvidenceFingerprint.MatchString(source.Fingerprint) || fingerprints[source.Fingerprint] || source.Side != "" || finding.Path != "" || finding.StartLine != 0 || finding.EndLine != 0 {
		return false
	}
	fingerprints[source.Fingerprint] = true
	return true
}
