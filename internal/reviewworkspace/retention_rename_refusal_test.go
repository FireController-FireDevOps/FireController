package reviewworkspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestPruneContinuesAfterConfirmedLocalRenameRefusal(t *testing.T) {
	type testCase struct {
		name string
		err  error
		want int
	}
	cases := []testCase{{"permission", os.ErrPermission, 1}, {"systemic", errors.New("synthetic storage failure"), 0}}
	if runtime.GOOS == "windows" {
		cases = append(cases, testCase{"sharing violation", syscall.Errno(32), 1})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "isolated")
			workspaces := filepath.Join(dir, "workspaces")
			for _, path := range []string{dir, filepath.Join(dir, "repositories"), workspaces} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{"review_attempt_" + strings.Repeat("1", 32), "review_attempt_" + strings.Repeat("2", 32)}
			for _, id := range ids {
				if err := os.Mkdir(filepath.Join(workspaces, id), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var blocked string
			checked := make(map[string]int)
			m := &Manager{root: dir}
			n, err := m.pruneWithRename(t.Context(), func(_ context.Context, id string) (bool, error) { checked[id]++; return true, nil }, func(root *os.Root, name, target string) error {
				if blocked == "" {
					blocked = name
					return &os.LinkError{Op: "rename", Old: name, New: target, Err: tc.err}
				}
				return root.Rename(name, target)
			})
			if n != tc.want || !errors.Is(err, tc.err) || len(checked) != tc.want+1 || checked[blocked] != 1 {
				t.Fatalf("removed=%d err=%v authorization checks=%v", n, err, checked)
			}
			for _, id := range ids {
				_, err := os.Lstat(filepath.Join(workspaces, id))
				if id == blocked || tc.want == 0 {
					if err != nil {
						t.Fatalf("untouched checkout %q missing: %v", id, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("independent checkout %q not removed: %v", id, err)
				}
				if _, err := os.Lstat(filepath.Join(workspaces, ".retired-"+id)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected retired path for %q: %v", id, err)
				}
			}
		})
	}
}
