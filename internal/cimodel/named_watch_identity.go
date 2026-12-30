// Package cimodel provides CI identities and diagnostic replies without provider, store,
// or transport dependencies.
package cimodel

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// NamedWatchIdentity is the fixed identity of a named CI comparison, not wire
// input or proof. AccountID is a nonsecret provider account identifier, not an
// installation token, API credential, consumer secret or machine identity.
type NamedWatchIdentity struct {
	Repository, HeadSHA, BaseSHA, MergeSHA, BaseRef, GateRef string
	JobName, CheckName                                       string
	RepositoryID, PullNumber, WorkflowID, RunID, Attempt     int64
	JobID, CheckRunID, CheckSuiteID, CheckAppID, AccountID   int64
}

var namedCIWatchSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

// Valid checks structural fields only; it does not attest provider results.
func (o NamedWatchIdentity) Valid() bool {
	for _, v := range []int64{o.RepositoryID, o.PullNumber, o.WorkflowID, o.RunID, o.Attempt, o.JobID, o.CheckRunID, o.CheckSuiteID, o.CheckAppID, o.AccountID} {
		if v < 1 {
			return false
		}
	}
	for _, v := range []string{o.HeadSHA, o.BaseSHA, o.MergeSHA} {
		if !namedCIWatchSHA.MatchString(v) || v == strings.Repeat("0", 40) {
			return false
		}
	}
	if o.MergeSHA == o.HeadSHA || o.MergeSHA == o.BaseSHA {
		return false
	}
	for _, v := range []string{o.Repository, o.BaseRef, o.GateRef, o.JobName, o.CheckName} {
		if v == "" || len(v) > 255 || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}
