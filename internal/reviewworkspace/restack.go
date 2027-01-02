package reviewworkspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RestackRequest brings one PR branch up to NewBase by merging NewBase into
// Head. Branch is the PR's head branch in the same repository.
type RestackRequest struct {
	RepositoryID int64
	Repository   string // canonical owner/name
	Branch       string
	Head         string
	NewBase      string
	// QuietFor skips a head committed more recently than this: its owner is
	// probably still working on it.
	QuietFor time.Duration
	// BeforePush checks live admission after preparation and immediately
	// before the push or an already-aligned branch's provider retarget.
	BeforePush func(context.Context) bool
	// Message is the merge commit message; empty names the new base.
	Message string
	// ContainedTrailer, set for integration, lets a conflicting merge record
	// NewBase as contained: when a commit on Head's first-parent line (the
	// newest 200) carries the line "<ContainedTrailer>: <NewBase>", someone
	// has already landed NewBase's content there by hand, so the merge keeps
	// Head's tree and only adds NewBase as a parent.
	ContainedTrailer string
}

// RestackResult is what happened. Conflicts lists the files that did not
// apply cleanly; nothing was pushed then.
type RestackResult struct {
	Outcome   string // pushed, conflict, busy, disabled
	NewHead   string
	Conflicts []string
	// Contained is true when the push only recorded NewBase as a parent
	// under ContainedTrailer; Conflicts then lists what the merge would
	// have conflicted in.
	Contained bool
}

var (
	restackSHA  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	restackRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	errRestack  = errors.New("restack failed")
)

const restackCommitter = "FireController"

// Restack merges the new base into the PR's head in a private scratch clone
// and pushes the result, which descends from the head it read, with a lease
// on that head: no commit already on the branch is ever dropped or rewritten.
// It never merges the PR and never touches any other branch.
func (m *Manager) Restack(ctx context.Context, token string, r RestackRequest) (RestackResult, error) {
	if m == nil || token == "" || !restackRepo.MatchString(r.Repository) ||
		!restackSHA.MatchString(r.Head) || !restackSHA.MatchString(r.NewBase) {
		return RestackResult{}, errConfiguration
	}
	if !m.validBranch(ctx, r.Branch) {
		return RestackResult{}, errConfiguration
	}
	// The private bare cache holds the objects; the scratch clone borrows
	// them, so a large repository is not fetched again.
	if err := m.Fetch(ctx, r.RepositoryID, r.Repository, r.Head, r.NewBase, token); err != nil {
		return RestackResult{}, errRestack
	}
	cache, err := m.CachePath(r.RepositoryID)
	if err != nil {
		return RestackResult{}, errRestack
	}
	return m.restackFrom(ctx, token, cache, "https://github.com/"+r.Repository+".git", r)
}

// validBranch leaves the spelling rules to Git, which allow more than ASCII.
func (m *Manager) validBranch(ctx context.Context, branch string) bool {
	if branch == "" || len(branch) > 1000 || strings.HasPrefix(branch, "-") {
		return false
	}
	_, err := m.output(ctx, m.root, "check-ref-format", "refs/heads/"+branch)
	return err == nil
}

func (m *Manager) restackFrom(ctx context.Context, token, cache, remote string, r RestackRequest) (RestackResult, error) {
	release, err := m.reserveBorrowerPublication(ctx)
	if err != nil {
		return RestackResult{}, errRestack
	}
	defer release()
	scratch, err := os.MkdirTemp(m.root, ".restack-")
	if err != nil {
		return RestackResult{}, errRestack
	}
	defer os.RemoveAll(scratch)
	// Any maintenance after this point sees the scratch borrower directory.
	release()
	if err = os.Chmod(scratch, 0o700); err != nil {
		return RestackResult{}, errRestack
	}
	git := func(token string, args ...string) (string, error) {
		return m.restackOutput(ctx, scratch, token, args...)
	}
	if _, err = git("", "init", "--quiet", "--template=", "."); err != nil {
		return RestackResult{}, errRestack
	}
	if err = os.MkdirAll(filepath.Join(scratch, ".git", "objects", "info"), 0o700); err != nil {
		return RestackResult{}, errRestack
	}
	if err = os.WriteFile(filepath.Join(scratch, ".git", "objects", "info", "alternates"), []byte(filepath.Join(cache, "objects")+"\n"), 0o600); err != nil {
		return RestackResult{}, errRestack
	}
	if r.QuietFor > 0 {
		committed, err := git("", "log", "-1", "--format=%ct", r.Head)
		seconds, parseErr := strconv.ParseInt(committed, 10, 64)
		if err != nil || parseErr != nil {
			return RestackResult{}, errRestack
		}
		if time.Since(time.Unix(seconds, 0)) < r.QuietFor {
			return RestackResult{Outcome: "busy"}, nil
		}
	}
	if _, err = git("", "checkout", "--quiet", "--detach", r.Head); err != nil {
		return RestackResult{}, errRestack
	}
	// A merge, never a rebase: a rebase drops merge commits and the changes
	// they carried, and rewrites published commits (#163 lost three Hosted
	// parser commits that way on 12 Dec 2026).
	message := r.Message
	if message == "" {
		message = "Restack onto parent " + r.NewBase
	}
	contained := false
	var conflicted []string
	mergeArgs := []string{"merge", "--quiet", "--no-edit"}
	if r.Message != "" {
		mergeArgs = append(mergeArgs, "--no-ff")
	}
	mergeArgs = append(mergeArgs, "-m", message, r.NewBase)
	if _, err = git("", mergeArgs...); err != nil {
		conflicts, _ := git("", "diff", "--name-only", "--diff-filter=U", "-z")
		_, _ = git("", "merge", "--abort")
		conflicted = restackConflictPaths(conflicts)
		if len(conflicted) == 0 {
			return RestackResult{}, errRestack
		}
		marked, err := m.containedMarked(git, r)
		if err != nil {
			return RestackResult{}, errRestack
		}
		if !marked {
			return RestackResult{Outcome: "conflict", Conflicts: conflicted}, nil
		}
		// "ours" keeps Head's tree exactly: nothing of NewBase is applied.
		contained = true
		message += "\n\nContent already landed under " + r.ContainedTrailer + ": " + r.NewBase + "; this merge changes no file.\nWould have conflicted in: " + displayConflictPaths(conflicted)
		if _, err = git("", "merge", "--quiet", "--no-edit", "-s", "ours", "-m", message, r.NewBase); err != nil {
			return RestackResult{}, errRestack
		}
	}
	head, err := git("", "rev-parse", "HEAD")
	if err != nil || !restackSHA.MatchString(head) {
		return RestackResult{}, errRestack
	}
	// The pushed head must keep every commit of the head that was read.
	if head != r.Head {
		if _, err = git("", "merge-base", "--is-ancestor", r.Head, head); err != nil {
			return RestackResult{}, errRestack
		}
	}
	if r.BeforePush != nil && !r.BeforePush(ctx) {
		return RestackResult{Outcome: "disabled"}, nil
	}
	if head == r.Head {
		return RestackResult{Outcome: "pushed", NewHead: head}, nil
	}
	if _, err = git(token, "push", "--quiet", "--no-verify", "--force-with-lease=refs/heads/"+r.Branch+":"+r.Head, "--", remote, head+":refs/heads/"+r.Branch); err != nil {
		return RestackResult{}, errRestack
	}
	if contained {
		return RestackResult{Outcome: "pushed", NewHead: head, Contained: true, Conflicts: conflicted}, nil
	}
	return RestackResult{Outcome: "pushed", NewHead: head}, nil
}

// containedMarked reports whether a commit on Head's newest 200 first-parent
// commits carries the line "<ContainedTrailer>: <NewBase>" (full SHA).
func (m *Manager) containedMarked(git func(string, ...string) (string, error), r RestackRequest) (bool, error) {
	if r.ContainedTrailer == "" {
		return false, nil
	}
	// Keep the same bounded first-parent history, but do not let the
	// aggregate length of its messages exhaust a single command's output.
	commits, err := git("", "log", "--first-parent", "-n", "200", "--format=%H", r.Head)
	if err != nil {
		return false, err
	}
	ids := strings.Split(commits, "\n")
	if len(ids) > 200 {
		return false, errRestack
	}
	for _, id := range ids {
		if !restackSHA.MatchString(id) {
			return false, errRestack
		}
	}
	want := r.ContainedTrailer + ": " + r.NewBase
	for _, id := range ids {
		body, err := git("", "show", "--no-patch", "--format=%B", id)
		if err != nil {
			return false, err
		}
		if containsExactLine(body, want) {
			return true, nil
		}
	}
	return false, nil
}

// containsExactLine compares the complete line, including any indentation.
func containsExactLine(body, want string) bool {
	for _, line := range strings.Split(body, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// displayConflictPaths quotes only message text; the returned paths remain literal.
func displayConflictPaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, path := range paths {
		quoted[i] = strconv.Quote(path)
	}
	return strings.Join(quoted, ", ")
}

// restackConflictPaths decodes Git's NUL-delimited names without changing paths.
// The output ends in NUL, so gitOutput's final-newline trim cannot change it.
func restackConflictPaths(output string) []string {
	var paths []string
	for _, path := range strings.Split(output, "\x00") {
		if path != "" {
			paths = append(paths, path)
			if len(paths) == 20 {
				break
			}
		}
	}
	return paths
}

func (m *Manager) restackOutput(ctx context.Context, directory, token string, args ...string) (string, error) {
	identity := []string{"-c", "user.name=" + restackCommitter, "-c", "user.email=firecontroller@localhost", "-c", "commit.gpgsign=false", "-c", "rebase.autoStash=false", "-c", "advice.detachedHead=false"}
	env := []string{"GIT_COMMITTER_NAME=" + restackCommitter, "GIT_COMMITTER_EMAIL=firecontroller@localhost", "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true"}
	return m.gitOutput(ctx, filepath.Clean(directory), token, env, append(identity, args...)...)
}
