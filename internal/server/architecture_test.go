package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNoGenericExecutionDependencies(t *testing.T) {
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, e := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if e != nil {
			return e
		}
		for _, imp := range f.Imports {
			s, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range []string{"os/exec", "github.com/mark3labs/mcp-go", "github.com/Azure/mcp-kubernetes", "github.com/Azure/azure-api-mcp", "internal/command", "internal/azcli"} {
				if s == bad || strings.Contains(s, bad+"/") {
					t.Errorf("%s imports prohibited execution dependency %s", path, s)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if ok && strings.Contains(fn.Name.Name, "Legacy") {
				t.Errorf("%s retains legacy entry point %s", path, fn.Name.Name)
			}
			return true
		})
		if strings.Contains(path, "ops") {
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if strings.Contains(string(b), "core.WithBudget(") {
				t.Errorf("%s resets an existing call budget", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
