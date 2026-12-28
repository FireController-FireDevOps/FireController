//go:build ignore

// Invoked by go-tests.py with go run. Parse only the files selected by go
// list, without executing package initialization or TestMain during planning.
package main

import (
	"encoding/json"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"log"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

func testName(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	first, _ := utf8.DecodeRuneInString(suffix)
	return ok && !unicode.IsLower(first)
}

func main() {
	var paths []string
	if err := json.NewDecoder(os.Stdin).Decode(&paths); err != nil {
		log.Fatal(err)
	}
	names := make(map[string][]string)
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			log.Fatal(err)
		}
		names[path] = []string{}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			// TestMain(*testing.T) is a test, TestMain(*testing.M) is the harness.
			if name == "TestMain" && len(fn.Type.Params.List) == 1 {
				if ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); ok {
					switch typ := ptr.X.(type) {
					case *ast.Ident:
						if typ.Name == "M" {
							continue
						}
					case *ast.SelectorExpr:
						if typ.Sel.Name == "M" {
							continue
						}
					}
				}
			}
			if testName(name, "Test") || testName(name, "Fuzz") {
				names[path] = append(names[path], name)
			}
		}
		for _, example := range doc.Examples(file) {
			if example.Output != "" || example.EmptyOutput {
				names[path] = append(names[path], "Example"+example.Name)
			}
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(names); err != nil {
		log.Fatal(err)
	}
}
