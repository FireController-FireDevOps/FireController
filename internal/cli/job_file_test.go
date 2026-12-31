package cli

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestJobFileClientBoundsAndSelectors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.html")
	args := []string{"--caption=Page", "job-one", "--key", "original", "--file", path}
	for _, size := range []int{0, client.MaxJobFileBytes + 1, client.MaxJobFileBytes} {
		content := strings.Repeat("a", size)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		call, ok := parseJobFile("file-add", args)
		if size != client.MaxJobFileBytes {
			if ok || call == nil || call.argumentDiagnostic == nil {
				t.Fatalf("size %d should produce a local diagnostic", size)
			}
			want := "A job takes files of at most 1.5 MiB. Crop a larger picture or save it as JPEG."
			if size == 0 {
				want = "The file in --file is empty. Select a nonempty file."
			}
			if got := call.argumentDiagnostic.Message; got != want {
				t.Fatalf("size %d diagnostic = %q, want %q", size, got, want)
			}
			continue
		}
		if !ok || call.key != "original" || call.id != "job-one" || call.file.Caption != "Page" || call.file.Data != base64.StdEncoding.EncodeToString([]byte(content)) {
			t.Fatal("lost upload data or request identity")
		}
	}
	if _, ok := parseJobFile("file-add", append(args, "--file=second")); ok {
		t.Fatal("duplicate path accepted")
	}
	if _, ok := parseJobFileRead([]string{"job-one", "file-one"}); ok {
		t.Fatal("accepted missing output")
	}
	if read, ok := parseJobFileRead([]string{"job-one", "--out=page.html", "file-one"}); !ok || read.job != "job-one" || read.file != "file-one" || read.out != "page.html" {
		t.Fatal("lost download selectors")
	}
	if call, ok := parseJobFile("file-remove", []string{"job-one", "file-one", "--key=remove"}); !ok || call.itemID != "file-one" || call.id != "job-one" || call.key != "remove" {
		t.Fatal("lost removal selectors")
	}
}

func TestJobFilePublishFailureAndRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "page.html")
	for _, fail := range []func(*os.File) error{
		func(f *os.File) error {
			if _, err := f.WriteString("partial"); err != nil {
				t.Fatal(err)
			}
			return os.ErrInvalid
		},
		func(f *os.File) error { return f.Close() },
	} {
		if err := publishJobFile(path, fail); err == nil {
			t.Fatal("reported success after failed write or close")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("left output or staging file: %v %v", entries, err)
		}
	}
	write := func(f *os.File) error { _, err := f.WriteString("complete"); return err }
	if err := publishJobFile(path, write); err != nil {
		t.Fatal(err)
	}
	if err := publishJobFile(path, func(f *os.File) error { _, err := f.WriteString("replacement"); return err }); err == nil {
		t.Fatal("overwrote output")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "complete" {
		t.Fatalf("output changed: %q %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected extra files: %v %v", entries, err)
	}
}

func TestJobFilePublishReportsMovedFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps an open folder from being renamed")
	}
	for _, replace := range []bool{false, true} {
		root := t.TempDir()
		dir, moved := filepath.Join(root, "out"), filepath.Join(root, "moved")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		err := publishJobFile(filepath.Join(dir, "page.html"), func(f *os.File) error {
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if replace {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "page.html"), []byte("other"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.WriteString("complete")
			return err
		})
		if !errors.Is(err, errJobFileFolderMoved) {
			t.Fatalf("replaced=%t: error = %v", replace, err)
		}
		if entries, err := os.ReadDir(moved); err != nil || len(entries) != 0 {
			t.Fatalf("left files in the moved folder: %v %v", entries, err)
		}
		if replace {
			if data, err := os.ReadFile(filepath.Join(dir, "page.html")); err != nil || string(data) != "other" {
				t.Fatalf("changed the other file: %q %v", data, err)
			}
		}
	}
}
