package retiredcoordimport

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The historical producer exists solely to seed regression fixtures. A
// production package must not regain the retired writer through this helper.
func TestRetiredProducerIsTestOnly(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal("cannot locate fixture source")
	}
	root := filepath.Clean(filepath.Join(here, "../../.."))
	const fixture = "github.com/FireController-FireDevOps/FireController/internal/fixturestore/retiredcoordimport"
	for _, dir := range []string{"cmd", "internal", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, spec := range f.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if imported == fixture {
					t.Errorf("production dependency on retired writer: %s", path)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
