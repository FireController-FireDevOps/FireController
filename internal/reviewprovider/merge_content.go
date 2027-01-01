package reviewprovider

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
)

type githubCompareBases struct {
	AheadBy    int64 `json:"ahead_by,required"`
	BehindBy   int64 `json:"behind_by,required"`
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
// merge commit lands there. The proof: the earlier and the live base commits
// have the same tree, and the head has the same single merge base with each, so
// a three-way merge has identical inputs. GitHub's compare names one merge base
// even when crossed merges leave several, so a base that has commits the head
// lacks must have exactly as many that the merge base lacks: then everything it
// shares with the head is in that merge base's history. When the head already
// contains both bases, both merges are the head itself. Anything else answers
// false. The answer for exact commits never changes, so it is remembered.
func (g *GitHub) SameMergeContent(ctx context.Context, c CICandidate) (bool, error) {
	if ctx == nil {
		return false, invalidSelector()
	}
	if ctx.Err() != nil {
		return false, providerTransportError(ctx, nil, false)
	}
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
	compare := func(base, head string) (raw githubCompareBases, err error) {
		// One commit per page keeps the body small; the base commit and the
		// merge base do not depend on the page.
		if err := g.getJSON(ctx, "/repos/"+c.Repository+"/compare/"+base+"..."+head, url.Values{"per_page": {"1"}}, &raw); err != nil {
			return raw, err
		}
		if raw.BaseCommit.SHA != base || !lowerCISHA(raw.BaseCommit.Commit.Tree.SHA) || !lowerCISHA(raw.MergeBaseCommit.SHA) || raw.AheadBy < 0 || raw.BehindBy < 0 {
			return raw, invalidResponse(false, http.StatusOK)
		}
		return raw, nil
	}
	old, err := compare(m.MergeBaseParentSHA, c.HeadSHA)
	if err != nil {
		return false, err
	}
	live, err := compare(m.LiveBaseSHA, c.HeadSHA)
	if err != nil {
		return false, err
	}
	mergeBase := old.MergeBaseCommit.SHA
	same := old.BaseCommit.Commit.Tree.SHA == live.BaseCommit.Commit.Tree.SHA && mergeBase == live.MergeBaseCommit.SHA
	if old.BaseCommit.Commit.Tree.SHA == live.BaseCommit.Commit.Tree.SHA && mergeBase == m.MergeBaseParentSHA && live.MergeBaseCommit.SHA == m.LiveBaseSHA {
		same = true
		mergeBase = c.HeadSHA
	}
	for base, toHead := range map[string]githubCompareBases{m.MergeBaseParentSHA: old, m.LiveBaseSHA: live} {
		if !same || base == mergeBase || mergeBase == c.HeadSHA {
			continue // an end of the comparison is its only merge base
		}
		fromMergeBase, err := compare(mergeBase, base)
		if err != nil {
			return false, err
		}
		same = fromMergeBase.MergeBaseCommit.SHA == mergeBase && fromMergeBase.BehindBy == 0 && fromMergeBase.AheadBy == toHead.BehindBy
	}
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
// proof leaves the mismatch for the caller to report, except provider backoff
// and cancellation of the enclosing collector (which are not negative comparisons).
func (g *GitHub) provenPreviousBase(ctx context.Context, c CICandidate) (CICandidate, error) {
	if ctx.Err() != nil {
		return c, providerTransportError(ctx, nil, false)
	}
	if c.State != "unproven" || c.Reason != "ci_merge_base_mismatch" || c.MergeBaseMismatch == nil {
		return c, nil
	}
	same, err := g.SameMergeContent(ctx, c)
	if err != nil {
		// A failed optional proof never credits the earlier merge. However,
		// an account-level failure must retain the original backoff evidence,
		// not become a mismatch; a prepared batch must also stop further I/O.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return c, err
		}
		// The admitted read can return a real provider refusal as the
		// collection ends. Record that evidence even if its context has
		// already been canceled; non-backoff failures retain cancellation
		// semantics below.
		noteCIBatchFailure(ctx, err)
		if GitHubBackoffEligible(err) {
			return c, err
		}
		if ctx.Err() != nil {
			return c, providerTransportError(ctx, nil, false)
		}
		return c, nil
	}
	if ctx.Err() != nil {
		return c, providerTransportError(ctx, nil, false)
	}
	if !same {
		return c, nil
	}
	proven := PreviousBaseMerge(c)
	if proven.State != "complete" {
		return c, nil
	}
	proven.MergeBaseMismatch = nil
	return proven, nil
}
