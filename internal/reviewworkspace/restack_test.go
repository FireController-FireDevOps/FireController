package reviewworkspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func restackGitEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Agent", "GIT_AUTHOR_EMAIL=agent@example.test",
		"GIT_COMMITTER_NAME=Agent", "GIT_COMMITTER_EMAIL=agent@example.test"}
}

type restackFixture struct {
	t      *testing.T
	origin string // bare "GitHub" repository the PR branches live in
	work   string
}

func (r restackFixture) git(dir string, args ...string) string {
	r.t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Env = restackGitEnv()
	out, err := command.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r restackFixture) commit(file, content string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.work, file), []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.git(r.work, "add", file)
	r.git(r.work, "commit", "-q", "-m", file)
	return r.git(r.work, "rev-parse", "HEAD")
}

func newRestackRepo(t *testing.T) restackFixture {
	root := t.TempDir()
	r := restackFixture{t: t, origin: filepath.Join(root, "origin.git"), work: filepath.Join(root, "work")}
	r.git(root, "init", "-q", "--bare", r.origin)
	r.git(root, "init", "-q", "-b", "main", r.work)
	return r
}

// keepsEveryCommit fails unless every commit of the old head is still on the
// pushed one: a restack never drops or rewrites a published commit.
func (r restackFixture) keepsEveryCommit(oldHead, newHead string) {
	r.t.Helper()
	if lost := r.git(r.origin, "rev-list", newHead+".."+oldHead); lost != "" {
		r.t.Fatalf("restack dropped commits of %s:\n%s", oldHead, lost)
	}
}

// A clean restack merges the parent's new head into the child and pushes with
// a lease; a conflict pushes nothing and names files.
func TestRestackConflictPathsPreserveLiteralNames(t *testing.T) {
	names := []string{" file.txt ", "quoted\"name.txt", "first\nsecond.txt", "ordinary.txt"}
	got := restackConflictPaths(strings.Join(names, "\x00") + "\x00")
	if !equalStrings(got, names) {
		t.Fatalf("conflict paths changed: %q", got)
	}
	if got = restackConflictPaths(strings.Repeat("ordinary.txt\x00", 25)); len(got) != 20 {
		t.Fatalf("conflict list exceeded its existing bound: %d", len(got))
	}
	if got = restackConflictPaths(""); len(got) != 0 {
		t.Fatalf("empty conflict output: %q", got)
	}
}

func TestRestackMergesTheMovedParentWithALease(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	r := newRestackRepo(t)
	r.commit("base.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "parent")
	r.commit("parent.txt", "one\n")
	r.git(r.work, "checkout", "-q", "-b", "child")
	child := r.commit("child.txt", "child\n")
	r.git(r.work, "checkout", "-q", "parent")
	newParent := r.commit("parent2.txt", "two\n")
	r.git(r.work, "push", "-q", r.origin, "main", "parent", "child")

	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	req := RestackRequest{Repository: "owner/repo", Branch: "child", Head: child, NewBase: newParent}
	// Deny at the final admission boundary after the merge is prepared.
	req.BeforePush = func(context.Context) bool {
		scratch, err := filepath.Glob(filepath.Join(m.root, ".restack-*"))
		if err != nil || len(scratch) != 1 || r.git(scratch[0], "log", "-1", "--format=%P", "HEAD") != child+" "+newParent {
			t.Fatal("live admission did not run after preparation", scratch, err)
		}
		return false
	}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, req)
	if err != nil || got.Outcome != "disabled" || r.git(r.origin, "rev-parse", "refs/heads/child") != child {
		t.Fatalf("disabled restack touched the remote: %+v %v", got, err)
	}
	req.BeforePush = nil
	got, err = m.restackFrom(t.Context(), "token", r.origin, r.origin, req)
	if err != nil || got.Outcome != "pushed" || got.NewHead == child {
		t.Fatalf("restack: %+v %v", got, err)
	}
	if head := r.git(r.origin, "rev-parse", "refs/heads/child"); head != got.NewHead {
		t.Fatalf("pushed head %s, want %s", head, got.NewHead)
	}
	if parents := r.git(r.origin, "log", "-1", "--format=%P", got.NewHead); parents != child+" "+newParent {
		t.Fatalf("parents %s, want the child then the new parent", parents)
	}
	r.keepsEveryCommit(child, got.NewHead)
	if committer := r.git(r.origin, "log", "-1", "--format=%cn", got.NewHead); committer != "FireController" {
		t.Fatalf("committer = %s", committer)
	}

	// The lease refuses to overwrite commits pushed after the read.
	r.git(r.work, "fetch", "-q", r.origin, "child")
	r.git(r.work, "checkout", "-q", "-B", "child", "FETCH_HEAD")
	r.commit("later.txt", "agent pushed meanwhile\n")
	r.git(r.work, "push", "-q", r.origin, "child")
	stale := RestackRequest{Repository: "owner/repo", Branch: "child", Head: child, NewBase: newParent}
	if _, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, stale); err == nil {
		t.Fatal("restack pushed over a newer head")
	}

	// A conflicting parent change: nothing pushed, files named.
	r.git(r.work, "fetch", "-q", r.origin, "child")
	r.git(r.work, "checkout", "-q", "-B", "child", "FETCH_HEAD")
	moved := r.commit("shared.txt", "child side\n")
	r.git(r.work, "push", "-q", r.origin, "child")
	r.git(r.work, "checkout", "-q", "parent")
	clash := r.commit("shared.txt", "parent side\n")
	r.git(r.work, "push", "-q", r.origin, "parent")
	got, err = m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "child", Head: moved, NewBase: clash})
	if err != nil || got.Outcome != "conflict" || len(got.Conflicts) != 1 || got.Conflicts[0] != "shared.txt" {
		t.Fatalf("conflict: %+v %v", got, err)
	}
	if head := r.git(r.origin, "rev-parse", "refs/heads/child"); head != moved {
		t.Fatal("a conflict pushed")
	}

	// A head committed moments ago is left to its owner.
	got, err = m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "child", Head: moved, NewBase: clash, QuietFor: time.Hour})
	if err != nil || got.Outcome != "busy" {
		t.Fatalf("busy: %+v %v", got, err)
	}
}

// A parent that was rewritten (rebased or amended) is merged in like any
// other; the child's commits all stay.
func TestRestackMergesARewrittenParent(t *testing.T) {
	r := newRestackRepo(t)
	r.commit("base.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "parent")
	r.commit("parent.txt", "one\n")
	r.git(r.work, "checkout", "-q", "-b", "child")
	child := r.commit("child.txt", "child\n")
	r.git(r.work, "checkout", "-q", "-B", "parent", "main")
	r.commit("parent.txt", "one\n")
	// A new message: the same commit made within one second has the same SHA.
	r.git(r.work, "commit", "-q", "--amend", "-m", "reworded")
	if r.git(r.work, "rev-parse", "HEAD") == r.git(r.work, "rev-parse", "child^") {
		t.Fatal("the parent was not rewritten")
	}
	rewritten := r.commit("parent2.txt", "two\n")
	r.git(r.work, "push", "-q", "-f", r.origin, "main", "parent", "child")
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "child", Head: child, NewBase: rewritten})
	if err != nil || got.Outcome != "pushed" {
		t.Fatalf("restack: %+v %v", got, err)
	}
	if parent := r.git(r.origin, "rev-parse", got.NewHead+"^2"); parent != rewritten {
		t.Fatalf("merged %s, want the rewritten parent %s", parent, rewritten)
	}
	r.keepsEveryCommit(child, got.NewHead)
}

// A branch kept current by merges keeps them and the changes they carried
// (#163 lost three commits to a rebase on 12 Dec 2026, and #140's rebase
// replayed old commits into conflicts its merges had already resolved).
func TestRestackMergesTheParentIntoABranchKeptCurrentByMerges(t *testing.T) {
	// Git launched by a hook may inherit another checkout's index.
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "absent", "index"))
	r := newRestackRepo(t)
	r.commit("shared.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "parent")
	r.commit("parent.txt", "one\n")
	r.git(r.work, "checkout", "-q", "-b", "child")
	r.commit("shared.txt", "child side\n")
	r.git(r.work, "checkout", "-q", "parent")
	clash := r.commit("shared.txt", "parent side\n")
	r.git(r.work, "checkout", "-q", "child")
	// Same isolated identity as r.git: on a runner with no global git
	// identity a bare merge refuses before writing MERGE_MSG.
	merge := exec.Command("git", "-C", r.work, "merge", "-q", clash)
	merge.Env = restackGitEnv()
	if out, err := merge.CombinedOutput(); err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("fixture merge should conflict: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(r.work, "shared.txt"), []byte("resolved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(r.work, "add", "shared.txt")
	r.git(r.work, "commit", "-q", "--no-edit")
	aligned := r.git(r.work, "rev-parse", "HEAD")
	r.git(r.work, "checkout", "-q", "parent")
	moved := r.commit("parent2.txt", "two\n")
	r.git(r.work, "push", "-q", r.origin, "main", "parent", "child")

	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "child", Head: aligned, NewBase: moved})
	if err != nil || got.Outcome != "pushed" {
		t.Fatalf("restack: %+v %v", got, err)
	}
	if parents := r.git(r.origin, "log", "-1", "--format=%P", got.NewHead); parents != aligned+" "+moved {
		t.Fatalf("parents %s, want the old head then the moved parent", parents)
	}
	r.keepsEveryCommit(aligned, got.NewHead)
	if content := r.git(r.origin, "show", got.NewHead+":shared.txt"); content != "resolved" {
		t.Fatalf("shared.txt = %q", content)
	}
}

// A linear branch whose commit-by-commit replay would conflict on a change
// the parent already carries merges cleanly.
func TestRestackMergesWhereAReplayWouldConflict(t *testing.T) {
	r := newRestackRepo(t)
	r.commit("shared.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "parent")
	r.commit("parent.txt", "one\n")
	r.git(r.work, "checkout", "-q", "-b", "child")
	r.commit("shared.txt", "first\n")
	child := r.commit("shared.txt", "final\n")
	r.git(r.work, "checkout", "-q", "parent")
	moved := r.commit("shared.txt", "final\n")
	r.git(r.work, "push", "-q", r.origin, "main", "parent", "child")

	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "child", Head: child, NewBase: moved})
	if err != nil || got.Outcome != "pushed" {
		t.Fatalf("restack: %+v %v", got, err)
	}
	if parents := r.git(r.origin, "log", "-1", "--format=%P", got.NewHead); parents != child+" "+moved {
		t.Fatalf("parents %s, want a merge of the moved parent", parents)
	}
	r.keepsEveryCommit(child, got.NewHead)
}

// Integration reuses the restack merge with the roles turned around: the
// integration branch's tip is the head and the PR head is merged into it,
// under the caller's message.
func TestRestackMergesAPullHeadIntoTheIntegrationBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	r := newRestackRepo(t)
	r.commit("base.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "develop")
	tip := r.commit("develop.txt", "develop\n")
	r.git(r.work, "checkout", "-q", "main")
	r.git(r.work, "checkout", "-q", "-b", "stack")
	head := r.commit("fix.txt", "fix\n")
	r.git(r.work, "push", "-q", r.origin, "main", "develop", "stack")
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, RestackRequest{Repository: "owner/repo", Branch: "develop", Head: tip, NewBase: head, Message: "Merge PR #7 head into develop"})
	if err != nil || got.Outcome != "pushed" || r.git(r.origin, "rev-parse", "refs/heads/develop") != got.NewHead {
		t.Fatalf("integration: %+v %v", got, err)
	}
	r.keepsEveryCommit(tip, got.NewHead)
	r.git(r.origin, "merge-base", "--is-ancestor", head, got.NewHead)
	if subject := r.git(r.origin, "log", "-1", "--format=%s", got.NewHead); subject != "Merge PR #7 head into develop" {
		t.Fatalf("merge message %q", subject)
	}
	if stack := r.git(r.origin, "rev-parse", "refs/heads/stack"); stack != head {
		t.Fatal("the PR branch moved", stack)
	}
}

func TestRestackPreservesExplicitMessageForFastForwardableHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	r := newRestackRepo(t)
	base := r.commit("base.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "child")
	tip := r.commit("next.txt", "next\n")
	r.git(r.work, "push", "-q", r.origin, "main", "child")
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	request := RestackRequest{Repository: "owner/repo", Branch: "main", Head: base,
		NewBase: tip, Message: "Retain the requested message"}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, request)
	if err != nil || got.Outcome != "pushed" {
		t.Fatalf("restack: %+v %v", got, err)
	}
	if subject := r.git(r.origin, "log", "-1", "--format=%s", got.NewHead); subject != request.Message {
		t.Fatalf("merge message %q", subject)
	}
	if parents := r.git(r.origin, "log", "-1", "--format=%P", got.NewHead); parents != base+" "+tip {
		t.Fatalf("parents %s", parents)
	}
	request.Head = got.NewHead
	again, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, request)
	if err != nil || again.NewHead != got.NewHead {
		t.Fatalf("already aligned restack: %+v %v", again, err)
	}
}

// A PR head whose content was landed by hand on the integration branch
// conflicts when merged. A commit naming that exact head under the
// contained trailer lets integration record it with a merge that keeps the
// branch's files; any other mark leaves the conflict to its owner.
func TestIntegrationRecordsAMarkedHeadWithoutChangingFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	r := newRestackRepo(t)
	r.commit("shared.txt", "base\n")
	r.git(r.work, "checkout", "-q", "-b", "stack")
	head := r.commit("shared.txt", "slice version\n")
	r.git(r.work, "checkout", "-q", "main")
	r.git(r.work, "checkout", "-q", "-b", "develop")
	r.commit("shared.txt", "reconciled version\n")
	if err := os.WriteFile(filepath.Join(r.work, "other.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(r.work, "add", "other.txt")
	r.git(r.work, "commit", "-q", "-m", "Reconcile slice\n\nContains-PR-Head: "+strings.Repeat("0", 40))
	unmarked := r.git(r.work, "rev-parse", "HEAD")
	r.git(r.work, "push", "-q", r.origin, "main", "develop", "stack")
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	request := RestackRequest{Repository: "owner/repo", Branch: "develop", Head: unmarked, NewBase: head, Message: "Merge PR #7 head into develop", ContainedTrailer: "Contains-PR-Head"}
	got, err := m.restackFrom(t.Context(), "token", r.origin, r.origin, request)
	if err != nil || got.Outcome != "conflict" || got.Contained || r.git(r.origin, "rev-parse", "refs/heads/develop") != unmarked {
		t.Fatalf("another head's mark must not contain this one: %+v %v", got, err)
	}
	request.ContainedTrailer = ""
	r.git(r.work, "commit", "-q", "--allow-empty", "-m", "Land slice\n\nContains-PR-Head: "+head)
	marked := r.git(r.work, "rev-parse", "HEAD")
	r.git(r.work, "push", "-q", r.origin, "develop")
	request.Head = marked
	if got, err = m.restackFrom(t.Context(), "token", r.origin, r.origin, request); err != nil || got.Outcome != "conflict" {
		t.Fatalf("without the trailer setting a mark is ignored: %+v %v", got, err)
	}
	request.ContainedTrailer = "Contains-PR-Head"
	got, err = m.restackFrom(t.Context(), "token", r.origin, r.origin, request)
	if err != nil || got.Outcome != "pushed" || !got.Contained || len(got.Conflicts) != 1 || got.Conflicts[0] != "shared.txt" {
		t.Fatalf("marked head: %+v %v", got, err)
	}
	if parents := r.git(r.origin, "log", "-1", "--format=%P", got.NewHead); parents != marked+" "+head {
		t.Fatalf("parents %s, want the tip then the head", parents)
	}
	if diff := r.git(r.origin, "diff", "--name-only", marked, got.NewHead); diff != "" {
		t.Fatalf("the merge changed files: %s", diff)
	}
	if r.git(r.origin, "rev-parse", "refs/heads/develop") != got.NewHead {
		t.Fatal("develop was not pushed")
	}
}

func TestRestackFollowsGitOnBranchNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	for branch, want := range map[string]bool{
		"child": true, "feature/c++": true, "feature/caf\u00e9": true,
		"": false, "-force": false, "a..b": false, "a b": false, "a:b": false, "a\nb": false, "a/": false, "x.lock": false, strings.Repeat("a", 1001): false,
	} {
		if got := m.validBranch(t.Context(), branch); got != want {
			t.Errorf("%q: got %v, want %v", branch, got, want)
		}
	}
}

func TestContainedMarkerWithLongCombinedHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	r := newRestackRepo(t)
	base := r.commit("base.txt", "base\n")
	// The body of any one commit is well within the output limit; together
	// they are larger than the bounded command output buffer.
	for i := 0; i < 70; i++ {
		r.git(r.work, "commit", "-q", "--allow-empty", "-m", strings.Repeat("ordinary project note ", 64))
	}
	head := r.git(r.work, "rev-parse", "HEAD")
	m, err := New(filepath.Join(t.TempDir(), "workspaces"), "git")
	if err != nil {
		t.Fatal(err)
	}
	git := func(token string, args ...string) (string, error) {
		return m.restackOutput(t.Context(), r.work, token, args...)
	}
	req := RestackRequest{Head: head, NewBase: base, ContainedTrailer: "Contains-PR-Head"}
	if got, err := m.containedMarked(git, req); err != nil || got {
		t.Fatalf("unmarked history should return false: %v %v", got, err)
	}
}

func TestDisplayConflictPathsPreservesNames(t *testing.T) {
	names := []string{"ordinary.txt", "project notes.md", "quoted\"name.txt"}
	want := `"ordinary.txt", "project notes.md", "quoted\"name.txt"`
	if got := displayConflictPaths(names); got != want {
		t.Fatalf("displayed names: %q", got)
	}
	if !equalStrings(names, []string{"ordinary.txt", "project notes.md", "quoted\"name.txt"}) {
		t.Fatalf("literal names changed: %q", names)
	}
}

func TestContainsExactLinePreservesFormatting(t *testing.T) {
	if !containsExactLine("Heading\nProject notes\nFooter", "Project notes") {
		t.Fatal("ordinary complete line was not found")
	}
	if containsExactLine("Heading\n  Project notes\nFooter", "Project notes") {
		t.Fatal("indentation was discarded")
	}
}
