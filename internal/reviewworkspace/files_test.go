package reviewworkspace_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewworkspace"
)

func commitChangedFiles(t *testing.T, f *fixture) {
	t.Helper()
	git(t, f.git, f.source, "add", "--all")
	git(t, f.git, f.source, "commit", "-m", "synthetic changed paths")
	f.candidate = git(t, f.git, f.source, "rev-parse", "HEAD")
	git(t, f.git, f.cache, "fetch", "--no-tags", "--", f.source, "refs/heads/candidate:refs/heads/candidate")
}

func TestReviewFileCountRenameThresholdAtOneHundredAndCanonicalPatchUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          int64
	}{
		{"exact", "", 100},
		{"similar_changed_content", "ignored.tmp\n#x\n", 100},
		{"below_threshold", "unrelated replacement content\n", 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			git(t, f.git, f.source, "switch", "candidate")
			if err := os.Rename(filepath.Join(f.source, ".gitignore"), filepath.Join(f.source, "renamed.ignore")); err != nil {
				t.Fatal(err)
			}
			if tc.content != "" {
				write(t, filepath.Join(f.source, "renamed.ignore"), tc.content, 0600)
			}
			for i := 0; i < 97; i++ {
				write(t, filepath.Join(f.source, fmt.Sprintf("added-%03d", i)), fmt.Sprintf("new content %d\n", i), 0600)
			}
			commitChangedFiles(t, &f)
			w := prepare(t, f, "rename_budget")
			raw, err := f.manager.ChangedFiles(t.Context(), w)
			if err != nil || len(raw) != 101 || !slices.Contains(raw, ".gitignore") || !slices.Contains(raw, "renamed.ignore") {
				t.Fatal("complete raw old/new paths changed", len(raw), err)
			}
			count, err := f.manager.ReviewFileCount(t.Context(), w)
			if err != nil || count != tc.want {
				t.Fatal("review budget count changed", count, err)
			}
			claims := slices.DeleteFunc(slices.Clone(raw), func(path string) bool { return path == ".gitignore" })
			covered, err := f.manager.CoversChangedFiles(t.Context(), w, claims)
			if err != nil || covered != (tc.want == 100) {
				t.Fatal("rename-aware coverage disagrees with materialized threshold", covered, err)
			}
			qualified, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, claims)
			wantCoverage := reviewworkspace.ChangedFileCoveragePartial
			if tc.want == 100 {
				wantCoverage = reviewworkspace.ChangedFileCoverageComplete
			}
			if err != nil || qualified != wantCoverage {
				t.Fatal("rename-aware coverage qualification disagrees with materialized threshold", qualified, err)
			}
			if covered, err := f.manager.CoversChangedFiles(t.Context(), w, raw); err != nil || !covered {
				t.Fatal("complete raw coverage was lost", covered, err)
			}
			// Mutable source refs cannot replace the exact admitted comparison.
			git(t, f.git, f.cache, "update-ref", "refs/heads/main", f.candidate)
			if again, err := f.manager.ReviewFileCount(t.Context(), w); err != nil || again != count {
				t.Fatal("mutable refs changed the review count", again, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, f.git, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--binary", "--full-index", "--no-renames", "--diff-algorithm=myers", "--src-prefix=a/", "--dst-prefix=b/", w.MergeBaseSHA, w.CandidateSHA, "--")
			command.Dir = w.Directory
			command.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
			patch, err := command.Output()
			hash := sha256.Sum256(patch)
			if err != nil || hex.EncodeToString(hash[:]) != w.PatchSHA256 || f.manager.Verify(t.Context(), w) != nil {
				t.Fatal("review count changed the canonical no-renames patch")
			}
		})
	}
}

func reviewCountShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func reviewCountGit(t *testing.T, f fixture, renamePass string) *reviewworkspace.Manager {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("controlled Git wrapper requires a Unix shell")
	}
	wrapper := filepath.Join(t.TempDir(), "count-git")
	script := "#!/bin/sh\nfor arg do\nif [ \"$arg\" = '--find-renames=50%' ]; then\n" + renamePass + "\nfi\ndone\nexec " + reviewCountShellQuote(f.git) + " \"$@\"\n"
	write(t, wrapper, script, 0700)
	m, err := reviewworkspace.New(f.root, wrapper)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReviewFileCountValidatesBothSidesBeforeCollapsingExactRename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("source name intentionally invalid on Windows")
	}
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	write(t, filepath.Join(f.source, "old\nname"), "exact retained content\n", 0600)
	commitChangedFiles(t, &f)
	base := f.candidate
	if err := os.Rename(filepath.Join(f.source, "old\nname"), filepath.Join(f.source, "portable-name")); err != nil {
		t.Fatal(err)
	}
	commitChangedFiles(t, &f)
	w, err := f.manager.Prepare(t.Context(), 42, "invalid_old_name", f.candidate, base)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "unexpected-exact-pass")
	m := reviewCountGit(t, f, "printf entered > "+reviewCountShellQuote(marker)+"\nexit 0")
	if count, err := m.ReviewFileCount(t.Context(), w); err == nil || count != 0 {
		t.Fatal("an exact rename hid a nonportable original path")
	}
	if covered, err := m.CoversChangedFiles(t.Context(), w, []string{"portable-name"}); err == nil || covered {
		t.Fatal("rename coverage hid a nonportable original path")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("rename collapsing ran before complete old/new path validation")
	}
}

func TestReviewFileCountRejectsMalformedOrForeignOutputAndFinalWorkspaceChanges(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name, output string
		mutate       bool
	}{
		{"unterminated", "source.txt", false},
		{"missing_all", "", false},
		{"missing_deletion", "source.txt\x00", false},
		{"missing_status_deletion", "M\x00source.txt\x00", false},
		{"bad_score", "R049\x00base-only.txt\x00source.txt\x00", false},
		{"duplicate", "M\x00source.txt\x00D\x00source.txt\x00", false},
		{"empty_path", "\x00", false},
		{"nonportable", "bad\\name\x00", false},
		{"foreign", "not-in-raw-list\x00", false},
		{"too_many_logical", "source.txt\x00base-only.txt\x00.gitignore\x00", false},
		{"count_bound", strings.Repeat("source.txt\x00", 10001), false},
		{"output_bound", strings.Repeat("a", (8<<20)+1), false},
		// Keep the malformed name-only cases above. Supply statuses too so
		// these cases reach path validation with Git's current output format.
		{"status_unterminated", "M\x00source.txt", false},
		{"status_empty_path", "M\x00\x00A\x00base-only.txt\x00", false},
		{"status_nonportable", "M\x00bad\\name\x00A\x00base-only.txt\x00", false},
		{"status_foreign", "M\x00not-in-raw-list\x00A\x00base-only.txt\x00", false},
		{"status_too_many_logical", "M\x00source.txt\x00A\x00base-only.txt\x00M\x00.gitignore\x00", false},
		{"status_count_bound", strings.Repeat("M\x00source.txt\x00", 10001), false},
		// Two raw paths permit five extra bytes for a rename status.
		{"status_output_bound", "M\x00" + strings.Repeat("a", (8<<20)+3) + "\x00", false},
		{"final_workspace", "M\x00source.txt\x00D\x00base-only.txt\x00", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := prepare(t, f, "count_"+tc.name)
			output := filepath.Join(t.TempDir(), "paths")
			write(t, output, tc.output, 0600)
			script := ""
			if tc.mutate {
				script = "printf changed > source.txt\n"
			}
			script += "exec /bin/cat " + reviewCountShellQuote(output)
			m := reviewCountGit(t, f, script)
			count, err := m.ReviewFileCount(t.Context(), w)
			if err == nil || count != 0 || strings.Contains(err.Error(), f.root) || tc.output != "" && strings.Contains(err.Error(), tc.output) {
				t.Fatal("invalid comparison count accepted or disclosed private details")
			}
			coverageWorkspace := w
			if tc.mutate {
				coverageWorkspace = prepare(t, f, "coverage_"+tc.name)
			}
			if covered, err := m.CoversChangedFiles(t.Context(), coverageWorkspace, []string{"source.txt"}); err == nil || covered {
				t.Fatal("invalid rename scope granted coverage", covered, err)
			}
		})
	}
}

func TestReviewFileCountEmptyAndCancelledReads(t *testing.T) {
	f := newFixture(t)
	w, err := f.manager.Prepare(t.Context(), 42, "empty_count", f.candidate, f.candidate)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := f.manager.ReviewFileCount(t.Context(), w); err != nil || count != 0 {
		t.Fatal("empty comparison did not return an explicit zero count", count, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if count, err := f.manager.ReviewFileCount(ctx, w); err == nil || count != 0 {
		t.Fatal("cancelled comparison accepted")
	}
	if _, err := f.manager.ReviewFileCount(nil, w); err == nil {
		t.Fatal("nil context accepted")
	}
	var missing *reviewworkspace.Manager
	if _, err := missing.ReviewFileCount(t.Context(), w); err == nil {
		t.Fatal("nil manager accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	marker := filepath.Join(t.TempDir(), "entered")
	m := reviewCountGit(t, f, "printf entered > "+reviewCountShellQuote(marker)+"\nexec /bin/sleep 5")
	ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.ReviewFileCount(ctx, w); done <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, entered := os.Stat(marker)
	cancel()
	select {
	case err := <-done:
		if entered != nil || err == nil || strings.Contains(err.Error(), f.root) {
			t.Fatal("rename-count pass did not cancel safely")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled rename-count pass did not join")
	}
}

func TestChangedFilesExactComparisonSortedAndPinned(t *testing.T) {
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	if err := os.Remove(filepath.Join(f.source, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.source, "source.txt"), filepath.Join(f.source, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.source, "nested space"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"z.txt", "--leading-option", "nested space/naïve 日本語.txt", "quote\"name.txt"} {
		write(t, filepath.Join(f.source, filepath.FromSlash(path)), "synthetic\n", 0600)
	}
	commitChangedFiles(t, &f)
	w := prepare(t, f, "changed_paths")
	w, err := f.manager.BindRepository(context.Background(), w, "synthetic/changed-files")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".gitignore", "base-only.txt", "source.txt", "renamed.txt", "z.txt", "--leading-option", "nested space/naïve 日本語.txt", "quote\"name.txt"}
	sort.Strings(want)
	got, err := f.manager.ChangedFiles(context.Background(), w)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("complete source comparison: %q, %v; wanted %q", got, err, want)
	}
	// A source rename appears as a delete and add. The comparison starts at the
	// merge base, so base-only.txt remains present even though it is also on base.
	write(t, filepath.Join(f.source, "later.txt"), "later branch contents\n", 0600)
	commitChangedFiles(t, &f)
	git(t, f.git, f.cache, "update-ref", "refs/heads/main", f.candidate)
	again, err := f.manager.ChangedFiles(context.Background(), w)
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatal("mutable branch refs changed the admitted path set")
	}
	if err := f.manager.Verify(context.Background(), w); err != nil {
		t.Fatal("path read changed the workspace")
	}
}

func TestChangedFilesEmptyIsSuccessfulAndCancellationIsSafe(t *testing.T) {
	f := newFixture(t)
	w, err := f.manager.Prepare(context.Background(), 42, "empty_paths", f.candidate, f.candidate)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := f.manager.ChangedFiles(context.Background(), w)
	if err != nil || paths == nil || len(paths) != 0 {
		t.Fatalf("empty comparison must be an explicit empty result: %v %v", paths, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	paths, err = f.manager.ChangedFiles(ctx, w)
	if err == nil || paths != nil || time.Since(started) > time.Second || strings.Contains(err.Error(), f.root) {
		t.Fatal("cancelled read did not fail promptly and safely")
	}
	if _, err := f.manager.ChangedFiles(nil, w); err == nil {
		t.Fatal("nil context accepted")
	}
	var missing *reviewworkspace.Manager
	if _, err := missing.ChangedFiles(context.Background(), w); err == nil {
		t.Fatal("missing manager accepted")
	}
}

func TestChangedFilesRejectsTamperedWorkspace(t *testing.T) {
	f := newFixture(t)
	for name, change := range map[string]func(*reviewworkspace.Workspace){
		"tracked": func(w *reviewworkspace.Workspace) {
			write(t, filepath.Join(w.Directory, "source.txt"), "changed", 0600)
		},
		"untracked":  func(w *reviewworkspace.Workspace) { write(t, filepath.Join(w.Directory, "extra.txt"), "extra", 0600) },
		"candidate":  func(w *reviewworkspace.Workspace) { w.CandidateSHA = f.base },
		"merge_base": func(w *reviewworkspace.Workspace) { w.MergeBaseSHA = f.base },
		"patch":      func(w *reviewworkspace.Workspace) { w.PatchSHA256 = strings.Repeat("a", 64) },
		"repository": func(w *reviewworkspace.Workspace) { w.RepositoryCanonical = "other/repository" },
		"comparison": func(w *reviewworkspace.Workspace) {
			git(t, f.git, w.Directory, "update-ref", w.ComparisonRef, f.candidate)
		},
		"directory": func(w *reviewworkspace.Workspace) { w.Directory = f.source },
	} {
		t.Run(name, func(t *testing.T) {
			w := prepare(t, f, "paths_"+name)
			change(&w)
			paths, err := f.manager.ChangedFiles(context.Background(), w)
			if err == nil || paths != nil || strings.Contains(err.Error(), f.root) {
				t.Fatal("tampered identity accepted or exposed private paths")
			}
		})
	}
}

func TestChangedFilesRejectsNonportableSourceNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("names intentionally invalid on Windows")
	}
	for _, name := range []string{"bad\nname", "bad\tname", "bad\\name", "C:drive-relative", "invalid-\xff"} {
		t.Run(fmt.Sprintf("%x", name), func(t *testing.T) {
			f := newFixture(t)
			git(t, f.git, f.source, "switch", "candidate")
			write(t, filepath.Join(f.source, name), "synthetic\n", 0600)
			commitChangedFiles(t, &f)
			w := prepare(t, f, "nonportable")
			paths, err := f.manager.ChangedFiles(context.Background(), w)
			if err == nil || paths != nil || strings.Contains(err.Error(), name) || strings.Contains(err.Error(), f.root) {
				t.Fatal("nonportable path was accepted, truncated or disclosed")
			}
		})
	}
}

func TestChangedFilesCountBoundReturnsNoPartialList(t *testing.T) {
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	if err := os.Mkdir(filepath.Join(f.source, "many"), 0700); err != nil {
		t.Fatal(err)
	}
	// Two existing changes plus these 9,999 paths exceed the 10,000-entry bound.
	// This uses real Git trees and one bounded fixture, rather than fake output.
	for i := 0; i < 9999; i++ {
		write(t, filepath.Join(f.source, "many", fmt.Sprintf("file-%05d", i)), "", 0600)
	}
	commitChangedFiles(t, &f)
	w := prepare(t, f, "too_many_paths")
	paths, err := f.manager.ChangedFiles(context.Background(), w)
	if err == nil || paths != nil || strings.Contains(err.Error(), f.root) {
		t.Fatal("oversized source comparison returned a partial or successful list")
	}
	if err := f.manager.Verify(context.Background(), w); err != nil {
		t.Fatal("bounded read mutated the workspace")
	}
}

func TestCoversChangedFilesStrictClaimsAndCompleteRawFastPath(t *testing.T) {
	f := newFixture(t)
	w := prepare(t, f, "coverage_claims")
	raw, err := f.manager.ChangedFiles(t.Context(), w)
	if err != nil || len(raw) != 2 {
		t.Fatal(raw, err)
	}
	marker := filepath.Join(t.TempDir(), "unexpected-rename-read")
	m := reviewCountGit(t, f, "printf entered > "+reviewCountShellQuote(marker)+"\nexit 1")
	for _, claims := range [][]string{raw, {raw[1], raw[0]}} {
		if covered, err := m.CoversChangedFiles(t.Context(), w, claims); err != nil || !covered {
			t.Fatal("full raw coverage added a rename read", covered, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("full raw set invoked rename detection")
	}
	for _, tc := range []struct {
		claims []string
		want   reviewworkspace.ChangedFileCoverage
	}{
		{claims: raw, want: reviewworkspace.ChangedFileCoverageComplete},
		{claims: []string{raw[1]}, want: reviewworkspace.ChangedFileCoveragePartial},
		{claims: []string{raw[0], raw[0]}, want: reviewworkspace.ChangedFileCoverageInvalid},
		{claims: []string{"foreign.txt", raw[1]}, want: reviewworkspace.ChangedFileCoverageInvalid},
		{claims: []string{}, want: reviewworkspace.ChangedFileCoverageInvalid},
	} {
		if got, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, tc.claims); err != nil || got != tc.want {
			t.Fatalf("unexpected comparison coverage qualification for %q: got=%d want=%d err=%v", tc.claims, got, tc.want, err)
		}
	}
	for _, claims := range [][]string{nil, {}, {raw[0], raw[0]}, {"foreign.txt", raw[1]}, {"../invalid"}, {raw[0]}, {raw[1]}} {
		if covered, err := f.manager.CoversChangedFiles(t.Context(), w, claims); err != nil || covered {
			t.Fatal("unproved coverage accepted", claims, covered, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if covered, err := m.CoversChangedFiles(ctx, w, raw); err == nil || covered {
		t.Fatal("cancelled coverage accepted")
	}
	if status, err := m.QualifyChangedFileCoverage(ctx, w, raw); err == nil || status != reviewworkspace.ChangedFileCoverageUnavailable || !reviewworkspace.IsOperationalError(err) || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled comparison did not report unavailable proof", status, err)
	}
	if covered, err := m.CoversChangedFiles(nil, w, raw); err == nil || covered {
		t.Fatal("nil coverage context accepted")
	}
	var absent *reviewworkspace.Manager
	if covered, err := absent.CoversChangedFiles(t.Context(), w, raw); err == nil || covered {
		t.Fatal("nil manager accepted")
	}
	empty, err := f.manager.Prepare(t.Context(), 42, "empty_coverage", f.candidate, f.candidate)
	if err != nil {
		t.Fatal(err)
	}
	if covered, err := f.manager.CoversChangedFiles(t.Context(), empty, nil); err != nil || covered {
		t.Fatal("empty comparison became completed coverage", covered, err)
	}
}

func TestQualifyChangedFileCoverageIgnoresUnclaimedBinaryPaths(t *testing.T) {
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	write(t, filepath.Join(f.source, "image.png"), "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00binary", 0o600)
	write(t, filepath.Join(f.source, "notes.md"), "text change\n", 0o600)
	commitChangedFiles(t, &f)
	w := prepare(t, f, "binary_coverage")
	raw, err := f.manager.ChangedFiles(t.Context(), w)
	if err != nil || !slices.Equal(raw, []string{"base-only.txt", "image.png", "notes.md", "source.txt"}) {
		t.Fatal(raw, err)
	}
	for _, tc := range []struct {
		claims []string
		want   reviewworkspace.ChangedFileCoverage
	}{
		{claims: []string{"base-only.txt", "notes.md", "source.txt"}, want: reviewworkspace.ChangedFileCoverageComplete},
		{claims: raw, want: reviewworkspace.ChangedFileCoverageComplete},
		{claims: []string{"base-only.txt", "source.txt"}, want: reviewworkspace.ChangedFileCoveragePartial},
		{claims: []string{"base-only.txt", "image.png", "notes.md"}, want: reviewworkspace.ChangedFileCoveragePartial},
	} {
		if got, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, tc.claims); err != nil || got != tc.want {
			t.Fatalf("binary-aware coverage for %q: got=%d want=%d err=%v", tc.claims, got, tc.want, err)
		}
	}
}

func TestBinaryFileTurnedIntoALinkMustBeClaimed(t *testing.T) {
	for _, kind := range []string{"symlink", "gitlink"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "symlink" && runtime.GOOS == "windows" {
				t.Skip("creating a symlink may require additional privileges on Windows")
			}
			f := newFixture(t)
			image := filepath.Join(f.source, "image.png")
			git(t, f.git, f.source, "switch", "candidate")
			write(t, image, "\x89PNG\x00binary", 0o600)
			commitChangedFiles(t, &f)
			f.base = f.candidate
			if err := os.Remove(image); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.source, "source.txt"), "another text change\n", 0o600)
			if kind == "symlink" {
				if err := os.Symlink("source.txt", image); err != nil {
					t.Fatal(err)
				}
				commitChangedFiles(t, &f)
			} else {
				git(t, f.git, f.source, "add", "source.txt")
				git(t, f.git, f.source, "update-index", "--cacheinfo", "160000,"+f.base+",image.png")
				git(t, f.git, f.source, "-c", "user.name=Synthetic", "-c", "user.email=synthetic@example.test", "commit", "--quiet", "-m", "gitlink")
				f.candidate = git(t, f.git, f.source, "rev-parse", "HEAD")
				git(t, f.git, f.source, "--git-dir="+f.cache, "fetch", "--quiet", f.source, f.candidate)
			}
			w := prepare(t, f, "binary_to_"+kind)
			if got, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, []string{"source.txt"}); err != nil || got != reviewworkspace.ChangedFileCoveragePartial {
				t.Fatalf("an unclaimed new link counted as reviewed: %d %v", got, err)
			}
			if got, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, []string{"image.png", "source.txt"}); err != nil || got != reviewworkspace.ChangedFileCoverageComplete {
				t.Fatalf("full claims: %d %v", got, err)
			}
		})
	}
}

func TestReviewFileCountAndCoverageIncludeTypeChanges(t *testing.T) {
	for _, kind := range []string{"symlink", "gitlink"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "symlink" && runtime.GOOS == "windows" {
				t.Skip("creating a symlink may require additional privileges on Windows")
			}
			f := newFixture(t)
			git(t, f.git, f.source, "switch", "candidate")
			const path = "fixture"
			entry := filepath.Join(f.source, path)
			write(t, entry, "ordinary fixture\n", 0o600)
			commitChangedFiles(t, &f)
			f.base = f.candidate

			if err := os.Remove(entry); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.source, "source.txt"), "ordinary source edit\n", 0o600)
			git(t, f.git, f.source, "add", "--", "source.txt")
			switch kind {
			case "symlink":
				if err := os.Symlink("source.txt", entry); err != nil {
					t.Fatal(err)
				}
				git(t, f.git, f.source, "add", "--", path)
			case "gitlink":
				// Record only a Git tree entry. There is no submodule checkout or configuration.
				git(t, f.git, f.source, "update-index", "--cacheinfo", "160000,"+f.base+","+path)
			}
			git(t, f.git, f.source, "commit", "-m", "synthetic type change")
			f.candidate = git(t, f.git, f.source, "rev-parse", "HEAD")
			git(t, f.git, f.cache, "fetch", "--no-tags", "--", f.source, "refs/heads/candidate:refs/heads/candidate")

			w := prepare(t, f, "kind_"+kind)
			status := git(t, f.git, w.Directory, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-status", w.MergeBaseSHA, w.CandidateSHA, "--")
			if status != "T\tfixture\nM\tsource.txt" {
				t.Fatalf("expected a Git type change and a text edit, got %q", status)
			}
			want := []string{path, "source.txt"}
			if paths, err := f.manager.ChangedFiles(t.Context(), w); err != nil || !slices.Equal(paths, want) {
				t.Fatalf("changed paths = %q, %v; want %q", paths, err, want)
			}
			if n, err := f.manager.ReviewFileCount(t.Context(), w); err != nil || n != int64(len(want)) {
				t.Fatalf("changed-file count = %d, %v; want %d", n, err, len(want))
			}
			if coverage, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, want); err != nil || coverage != reviewworkspace.ChangedFileCoverageComplete {
				t.Fatalf("full claims = %v, %v; want complete", coverage, err)
			}
			if coverage, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, []string{"source.txt"}); err != nil || coverage != reviewworkspace.ChangedFileCoveragePartial {
				t.Fatalf("claims omitting the type change = %v, %v; want partial", coverage, err)
			}
		})
	}
}

func TestChangedGitlinkIsPartOfOrdinaryReviewComparison(t *testing.T) {
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	const module = "modules/fixture"
	commit := func() {
		git(t, f.git, f.source, "commit", "-m", "ordinary gitlink change")
		f.candidate = git(t, f.git, f.source, "rev-parse", "HEAD")
		git(t, f.git, f.cache, "fetch", "--no-tags", "--", f.source, "refs/heads/candidate:refs/heads/candidate")
	}
	git(t, f.git, f.source, "update-index", "--add", "--cacheinfo", "160000,"+f.ancestor+","+module)
	commit()
	base := f.candidate
	git(t, f.git, f.source, "update-index", "--add", "--cacheinfo", "160000,"+base+","+module)
	write(t, filepath.Join(f.source, "source.txt"), "ordinary accompanying edit\n", 0600)
	git(t, f.git, f.source, "add", "--", "source.txt")
	commit()
	w, err := f.manager.Prepare(t.Context(), 42, "gitlink_comparison", f.candidate, base)
	if err != nil {
		t.Fatal(err)
	}
	git(t, f.git, w.Directory, "config", "diff.ignoreSubmodules", "all")
	git(t, f.git, w.Directory, "config", "diff.submodule", "log")
	if err := f.manager.Verify(t.Context(), w); err != nil {
		t.Fatalf("verify canonical comparison after local config changes: %v", err)
	}
	if count, err := f.manager.ReviewFileCount(t.Context(), w); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if coverage, err := f.manager.QualifyChangedFileCoverage(t.Context(), w, []string{"source.txt"}); err != nil || coverage != reviewworkspace.ChangedFileCoveragePartial {
		t.Fatal(coverage, err)
	}
	if covered, err := f.manager.CoversChangedFiles(t.Context(), w, []string{"source.txt", module}); err != nil || !covered {
		t.Fatal(covered, err)
	}
}

// A reviewed commit's own .gitmodules must not hide its submodule pointer
// change, and a workspace kept from before this rule still verifies.
func TestGitmodulesIgnoreCannotHideGitlinkFromReview(t *testing.T) {
	f := newFixture(t)
	git(t, f.git, f.source, "switch", "candidate")
	const module = "modules/fixture"
	write(t, filepath.Join(f.source, ".gitmodules"), "[submodule \"fixture\"]\n\tpath = "+module+"\n\turl = https://example.invalid/fixture\n\tignore = all\n", 0600)
	git(t, f.git, f.source, "add", "--", ".gitmodules")
	git(t, f.git, f.source, "update-index", "--add", "--cacheinfo", "160000,"+f.ancestor+","+module)
	git(t, f.git, f.source, "commit", "-m", "ignored gitlink")
	base := git(t, f.git, f.source, "rev-parse", "HEAD")
	git(t, f.git, f.source, "update-index", "--add", "--cacheinfo", "160000,"+base+","+module)
	git(t, f.git, f.source, "commit", "-m", "move the ignored gitlink")
	f.candidate = git(t, f.git, f.source, "rev-parse", "HEAD")
	git(t, f.git, f.cache, "fetch", "--no-tags", "--", f.source, "refs/heads/candidate:refs/heads/candidate")
	w, err := f.manager.Prepare(t.Context(), 42, "gitmodules_ignore", f.candidate, base)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := f.manager.ReviewFileCount(t.Context(), w); err != nil || count != 1 {
		t.Fatal("the moved gitlink is not in the review", count, err)
	}
	if covered, err := f.manager.CoversChangedFiles(t.Context(), w, []string{module}); err != nil || !covered {
		t.Fatal(covered, err)
	}

	// The digest an older controller stored left the gitlink out.
	command := exec.Command(f.git, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--binary", "--full-index", "--no-renames", "--diff-algorithm=myers", "--src-prefix=a/", "--dst-prefix=b/", w.MergeBaseSHA, w.CandidateSHA, "--")
	command.Dir = w.Directory
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	old, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(old)
	legacy := w
	legacy.PatchSHA256 = hex.EncodeToString(digest[:])
	if legacy.PatchSHA256 == w.PatchSHA256 {
		t.Fatal("the stored digest already left the gitlink out")
	}
	if err := f.manager.Verify(t.Context(), legacy); err != nil {
		t.Fatalf("a workspace kept from before the gitlink rule no longer verifies: %v", err)
	}
	legacy.PatchSHA256 = strings.Repeat("0", 64)
	if err := f.manager.Verify(t.Context(), legacy); err == nil {
		t.Fatal("an unrelated digest verified")
	}
}
