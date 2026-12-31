package buildinfo

import (
	"regexp"
	"sync/atomic"
)

var releaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

var namedRelease atomic.Pointer[string]

// NameRelease tells a build without embedded Git metadata which commit it was
// made from. Container builds learn it from the client bundles baked in beside
// them. Embedded metadata always wins.
func NameRelease(commit string) { namedRelease.Store(&commit) }

// Release is the commit this executable was built from, empty when unknown.
// modified means the sources differed from that commit, or may have.
func Release() (commit string, modified bool) {
	return release(revision, state, namedRelease.Load())
}

func release(revision, state string, named *string) (string, bool) {
	if releaseCommit.MatchString(revision) {
		return revision, state != "clean"
	}
	if named != nil && releaseCommit.MatchString(*named) {
		return *named, false
	}
	return "", false
}
