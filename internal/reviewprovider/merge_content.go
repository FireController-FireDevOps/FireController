package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"sync"
)

type githubCompareBases struct {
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
// have the same tree, and the head has the same merge base with each, so a
// three-way merge has identical inputs. Anything else answers false. The
// answer for exact commits never changes, so it is remembered.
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
	read := func(base string) (tree, mergeBase string, err error) {
		var raw githubCompareBases
		// One commit per page keeps the body small; the base commit and the
		// merge base do not depend on the page.
		if err := g.getJSON(ctx, "/repos/"+c.Repository+"/compare/"+base+"..."+c.HeadSHA, url.Values{"per_page": {"1"}}, &raw); err != nil {
			return "", "", err
		}
		if raw.BaseCommit.SHA != base || !lowerCISHA(raw.BaseCommit.Commit.Tree.SHA) || !lowerCISHA(raw.MergeBaseCommit.SHA) {
			return "", "", invalidResponse(false, http.StatusOK)
		}
		return raw.BaseCommit.Commit.Tree.SHA, raw.MergeBaseCommit.SHA, nil
	}
	oldTree, oldMergeBase, err := read(m.MergeBaseParentSHA)
	if err != nil {
		return false, err
	}
	liveTree, liveMergeBase, err := read(m.LiveBaseSHA)
	if err != nil {
		return false, err
	}
	same := oldTree == liveTree && oldMergeBase == liveMergeBase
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
	if same, err := g.SameMergeContent(ctx, c); err != nil || !same {
		return c
	}
	proven := PreviousBaseMerge(c)
	if proven.State != "complete" {
		return c
	}
	proven.MergeBaseMismatch = nil
	return proven
}
