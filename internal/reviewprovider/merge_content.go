package reviewprovider

import (
	"context"
	"errors"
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
// both comparisons must have identical three-way merge inputs. Endpoint
// comparisons in the same ancestor direction suffice. Otherwise both must
// report the same merge base M, with a count proof that M is unique: for each
// base B beyond M, compare M...B and require its positive ahead count to
// equal the behind count of B...head. M is an ancestor of B and head, so
// equality shows every ancestor of B outside M is absent from head. No other
// best common ancestor can remain, even in a criss-cross history.
// Anything less answers false. Exact commit facts are remembered.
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
		if ctx.Err() != nil {
			return false, providerTransportError(ctx, nil, false)
		}
		return known, nil
	}
	read := func(base, head string) (githubCompareBases, error) {
		var raw githubCompareBases
		// One commit per page keeps the body small; the base commit, merge
		// base and total ahead/behind counts do not depend on the page.
		if err := g.getJSON(ctx, "/repos/"+c.Repository+"/compare/"+base+"..."+head, url.Values{"per_page": {"1"}}, &raw); err != nil {
			return raw, err
		}
		if raw.BaseCommit.SHA != base || !lowerCISHA(raw.BaseCommit.Commit.Tree.SHA) || !lowerCISHA(raw.MergeBaseCommit.SHA) ||
			raw.AheadBy < 0 || raw.BehindBy < 0 {
			return raw, invalidResponse(false, http.StatusOK)
		}
		return raw, nil
	}
	direction := func(raw githubCompareBases, base, head string) int {
		switch {
		case raw.MergeBaseCommit.SHA == base && raw.Status == "ahead" && raw.AheadBy > 0 && raw.BehindBy == 0:
			return 1 // base is an ancestor of head
		case raw.MergeBaseCommit.SHA == head && raw.Status == "behind" && raw.AheadBy == 0 && raw.BehindBy > 0:
			return -1 // head is an ancestor of base
		}
		return 0
	}
	old, err := read(m.MergeBaseParentSHA, c.HeadSHA)
	if err != nil {
		return false, err
	}
	live, err := read(m.LiveBaseSHA, c.HeadSHA)
	if err != nil {
		return false, err
	}
	same := false
	if old.BaseCommit.Commit.Tree.SHA == live.BaseCommit.Commit.Tree.SHA {
		oldDirection := direction(old, m.MergeBaseParentSHA, c.HeadSHA)
		liveDirection := direction(live, m.LiveBaseSHA, c.HeadSHA)
		if oldDirection != 0 && oldDirection == liveDirection {
			same = true
		} else if common := old.MergeBaseCommit.SHA; common == live.MergeBaseCommit.SHA && common != c.HeadSHA &&
			old.AheadBy > 0 && old.AheadBy == live.AheadBy {
			uniqueBase := func(raw githubCompareBases, base string) (bool, error) {
				if base == common {
					return direction(raw, base, c.HeadSHA) == 1, nil
				}
				if raw.Status != "diverged" || raw.AheadBy <= 0 || raw.BehindBy <= 0 {
					return false, nil
				}
				proof, err := read(common, base)
				return err == nil && direction(proof, common, base) == 1 && proof.AheadBy == raw.BehindBy, err
			}
			oldUnique, err := uniqueBase(old, m.MergeBaseParentSHA)
			if err != nil {
				return false, err
			}
			if oldUnique {
				same, err = uniqueBase(live, m.LiveBaseSHA)
				if err != nil {
					return false, err
				}
			}
		}
	}
	if ctx.Err() != nil {
		return false, providerTransportError(ctx, nil, false)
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
