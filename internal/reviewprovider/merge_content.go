package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"sync"
)

type githubCompareBases struct {
	Status     string `json:"status,required"`
	AheadBy    int64  `json:"ahead_by,required"`
	BehindBy   int64  `json:"behind_by,required"`
	BaseCommit struct {
		SHA    string `json:"sha,required"`
		Commit struct {
			Tree struct {
				SHA string `json:"sha,required"`
			} `json:"tree,required"`
		} `json:"commit,required"`
	} `json:"base_commit,required"`
	MergeBaseCommit struct {
		SHA string `json:"sha,required"`
	} `json:"merge_base_commit,required"`
}

var sameMergeContents = struct {
	sync.Mutex
	known map[string]bool
}{known: map[string]bool{}}

// SameMergeContent reports whether GitHub's test merge on an earlier base is
// provably the comparison a fresh test merge on the live base would be. GitHub
// can keep the older merge after a base moves without changing its content,
// for example when a stacked PR is retargeted onto main just as its parent's
// merge commit lands there. The earlier and live base trees must match, and
// each comparison must prove an endpoint is its unique best merge base, in
// the same ancestor direction for both comparisons. GitHub's compare API
// returns only one merge_base_commit, not every best merge base: matching
// non-endpoint values cannot exclude criss-cross history. In an endpoint
// comparison all other common ancestors are ancestors of that endpoint,
// and the two same-direction comparisons have identical three-way input trees.
// Anything less answers false. Exact commit facts are remembered.
func (g *GitHub) SameMergeContent(ctx context.Context, c CICandidate) (bool, error) {
	m := c.MergeBaseMismatch
	if c.State != "unproven" || c.Reason != "ci_merge_base_mismatch" || m == nil || c.MergeSHA != "" || !validRepositorySelector(c.Repository) ||
		!lowerCISHA(c.HeadSHA) || !lowerCISHA(m.LiveBaseSHA) || !lowerCISHA(m.MergeBaseParentSHA) || !lowerCISHA(m.MergeSHA) ||
		m.LiveBaseSHA == m.MergeBaseParentSHA || m.MergeBaseParentSHA == c.HeadSHA || m.LiveBaseSHA == c.HeadSHA {
		return false, nil
	}
	key := c.Repository + "\x00" + m.MergeBaseParentSHA + "\x00" + m.LiveBaseSHA + "\x00" + c.HeadSHA
	sameMergeContents.Lock()
	known, ok := sameMergeContents.known[key]
	sameMergeContents.Unlock()
	if ok {
		return known, nil
	}
	read := func(base string) (tree string, direction int, err error) {
		var raw githubCompareBases
		// One commit per page keeps the body small; the base commit and the
		// merge base do not depend on the page.
		if err := g.getJSON(ctx, "/repos/"+c.Repository+"/compare/"+base+"..."+c.HeadSHA, url.Values{"per_page": {"1"}}, &raw); err != nil {
			return "", 0, err
		}
		if raw.BaseCommit.SHA != base || !lowerCISHA(raw.BaseCommit.Commit.Tree.SHA) || !lowerCISHA(raw.MergeBaseCommit.SHA) {
			return "", 0, invalidResponse(false, http.StatusOK)
		}
		// An ancestor endpoint is itself the unique best merge base; unlike
		// a reported interior base, it cannot conceal an incomparable one.
		switch {
		case raw.MergeBaseCommit.SHA == base && raw.Status == "ahead" && raw.AheadBy > 0 && raw.BehindBy == 0:
			direction = 1 // base is an ancestor of head
		case raw.MergeBaseCommit.SHA == c.HeadSHA && raw.Status == "behind" && raw.AheadBy == 0 && raw.BehindBy > 0:
			direction = -1 // head is an ancestor of base
		}
		return raw.BaseCommit.Commit.Tree.SHA, direction, nil
	}
	oldTree, oldDirection, err := read(m.MergeBaseParentSHA)
	if err != nil {
		return false, err
	}
	liveTree, liveDirection, err := read(m.LiveBaseSHA)
	if err != nil {
		return false, err
	}
	same := oldTree == liveTree && oldDirection != 0 && oldDirection == liveDirection
	sameMergeContents.Lock()
	if len(sameMergeContents.known) >= 1024 {
		clear(sameMergeContents.known)
	}
	sameMergeContents.known[key] = same
	sameMergeContents.Unlock()
	return same, nil
}

// provenPreviousBase lets a CI read judge GitHub's test merge on an earlier
// base when SameMergeContent proves it is the comparison a merge on the live
// base would be, as the merge gate does. The candidate then names that merge
// and its real base parent, without the mismatch record. A failed or negative
// proof leaves the mismatch for the caller to report.
func (g *GitHub) provenPreviousBase(ctx context.Context, c CICandidate) CICandidate {
	if c.State != "unproven" || c.Reason != "ci_merge_base_mismatch" || c.MergeBaseMismatch == nil {
		return c
	}
	same, err := g.SameMergeContent(ctx, c)
	if err != nil {
		// A failed optional proof never credits the earlier merge. However,
		// an account-level failure in a prepared batch must stop further I/O
		// and retain the original backoff evidence, not become a mismatch.
		noteCIBatchFailure(ctx, err)
		return c
	}
	if !same {
		return c
	}
	proven := PreviousBaseMerge(c)
	if proven.State != "complete" {
		return c
	}
	proven.MergeBaseMismatch = nil
	return proven
}
