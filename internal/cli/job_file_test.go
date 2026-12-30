package cli

import (
	"encoding/base64"
	"os"
	"path/filepath"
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
