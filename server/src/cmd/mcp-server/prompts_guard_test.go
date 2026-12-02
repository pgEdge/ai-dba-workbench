/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	promptsImportPath = "github.com/pgedge/ai-workbench/server/internal/prompts"
	promptGateHint    = "MCP prompts are not privilege-gated: before registering " +
		"one, add a context to mcp.PromptProvider (List and Execute) and " +
		"gate prompts/list and prompts/get with RBACChecker.CanAccessMCPItem " +
		"in both internal/mcp/server.go and internal/mcp/http_server.go"
)

// TestProductionRegistersNoUngatedPrompts fails as soon as production
// code serves a prompt while prompts/list and prompts/get are ungated.
// It checks the registry initMCPServer installs, then scans the source
// for a prompt built, or a provider installed, anywhere else.
func TestProductionRegistersNoUngatedPrompts(t *testing.T) {
	if got := newPromptRegistry().List(); len(got) != 0 {
		t.Fatalf("newPromptRegistry registers %d prompt(s) %v; %s",
			len(got), got, promptGateHint)
	}

	const srcRoot = "../.."
	fset := token.NewFileSet()
	setCalls := 0
	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		promptsName := promptsPackageName(file)
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if isPromptType(n.Type, file.Name.Name, promptsName) {
					t.Errorf("%s builds a prompts.Prompt; %s",
						fset.Position(n.Pos()), promptGateHint)
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "SetPromptProvider" {
					return true
				}
				setCalls++
				if !isNewPromptRegistryCall(n.Args) {
					t.Errorf("%s installs a prompt provider other than "+
						"newPromptRegistry(); %s",
						fset.Position(n.Pos()), promptGateHint)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", srcRoot, err)
	}
	if setCalls == 0 {
		t.Fatal("no SetPromptProvider call found; has initMCPServer changed shape?")
	}
}

// promptsPackageName returns the name file uses for the prompts
// package, or "" when it does not import it.
func promptsPackageName(file *ast.File) string {
	for _, imp := range file.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err != nil || path != promptsImportPath {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "prompts"
	}
	return ""
}

// isPromptType reports whether expr names prompts.Prompt, either
// qualified from another package or bare inside package prompts.
func isPromptType(expr ast.Expr, pkg, promptsName string) bool {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		return ok && promptsName != "" && x.Name == promptsName && e.Sel.Name == "Prompt"
	case *ast.Ident:
		return pkg == "prompts" && e.Name == "Prompt"
	}
	return false
}

// isNewPromptRegistryCall reports whether args is exactly a call to
// newPromptRegistry().
func isNewPromptRegistryCall(args []ast.Expr) bool {
	if len(args) != 1 {
		return false
	}
	call, ok := args[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	ident, ok := call.Fun.(*ast.Ident)
	return ok && ident.Name == "newPromptRegistry"
}
