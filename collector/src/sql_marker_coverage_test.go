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
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// The "Hide monitoring queries" toggle on the Top Queries panel can only
// hide a statement that carries one of the two Workbench markers: the
// probe alias that WrapQuery adds, or the comment that sqlmarker.Tag
// adds. Every untagged statement the collector issues therefore shows up
// in that panel as though it were the user's own workload, which is how
// the capability checks of issue #912 leaked. The scanner below walks
// the collector's source and fails on any Query, QueryRow, Exec, Prepare
// or Batch.Queue call whose SQL it cannot trace back to one of those two
// functions, so that a new untagged statement is caught here rather than
// by a user.

// sqlCallMethods maps the pgx methods that take SQL to the position of
// their SQL argument.
var sqlCallMethods = map[string]int{
	"Query":    1,
	"QueryRow": 1,
	"Exec":     1,
	"Prepare":  2, // Prepare(ctx, name, sql)
	"Queue":    0, // Batch.Queue(sql, args...)
}

// markerFuncs maps each function whose result carries a marker to the
// package that must qualify it. probes.WrapQuery is also accepted
// unqualified, since the probes package calls it that way; an
// unqualified Tag is some other function.
var markerFuncs = map[string]string{
	"Tag":       "sqlmarker",
	"WrapQuery": "probes",
}

// untaggedSQLExemptFiles lists the source files, relative to
// collector/src, whose statements are deliberately left untagged.
var untaggedSQLExemptFiles = map[string]string{
	// Schema migrations run once per upgrade, inside their own
	// transaction, and are not recurring Workbench overhead.
	"database/schema.go": "one-off schema migrations",
	// The ColdFront setup statements run once at startup, and most are
	// DDL built from identifiers that sqlmarker.Tag cannot safely be
	// applied to without a per-statement review.
	"database/coldfront_schema.go": "one-off ColdFront schema setup",
	"database/coldfront_check.go":  "one-off ColdFront compatibility check",
	"database/coldfront_insert.go": "one-off ColdFront helper installation",
}

// sqlScanPackage holds the parsed non-test files of one package, with
// the package-level declarations needed to resolve an identifier or a
// call to a local function.
type sqlScanPackage struct {
	fset  *token.FileSet
	files map[string]*ast.File
	vars  map[string]ast.Expr
	funcs map[string]*ast.FuncDecl
	// pkgSpecs holds the package-level value declarations, so that a
	// package-level variable can be told apart from a local one.
	pkgSpecs map[*ast.ValueSpec]bool
	// reassigns records every assignment to a variable other than its
	// declaring one, keyed by "pkg:<name>" for a package-level variable
	// and by the variable's *ast.Object for any other.
	reassigns map[any][]sqlAssign
}

// sqlAssign is one assignment to a variable: the statement and the
// position of the variable on its left-hand side.
type sqlAssign struct {
	stmt *ast.AssignStmt
	idx  int
}

// TestCollectorSQLIsTagged fails on any statement the collector issues
// without a Workbench marker (issue #912).
func TestCollectorSQLIsTagged(t *testing.T) {
	t.Parallel()

	// A renamed file would otherwise drop out of the exemption list
	// unnoticed and leave a stale entry behind.
	for file := range untaggedSQLExemptFiles {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("exempt file %s: %v", file, err)
		}
	}

	pkgs := parseSQLScanPackages(t, ".")
	var problems []string
	for _, pkg := range pkgs {
		problems = append(problems, pkg.untaggedCalls()...)
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Errorf("untagged SQL: %s; wrap it in sqlmarker.Tag (or "+
			"probes.WrapQuery for a probe's main query) so the "+
			"\"Hide monitoring queries\" toggle can hide it", p)
	}
}

// TestSQLMarkerScanner_Classification checks the scanner itself against
// the shapes it must accept and reject, so that a change to it cannot
// quietly turn the coverage test above into a no-op.
func TestSQLMarkerScanner_Classification(t *testing.T) {
	t.Parallel()

	const src = `package fake

import "github.com/pgedge/ai-workbench/pkg/sqlmarker"

var taggedVar = sqlmarker.Tag("SELECT 1")
var plainVar = "SELECT 1"

// Reassigned in this file and used from other.go, where the parser
// leaves the identifier unresolved.
var crossFileVar = sqlmarker.Tag("SELECT 1")

func resetCrossFile() { crossFileVar = "SELECT 2" }

func taggedBuilder() string { return sqlmarker.Tag("SELECT 1") }
func twiceBuilder(b bool) string {
	if b {
		return taggedBuilder()
	}
	return taggedBuilder()
}
func plainBuilder() string  { return "SELECT 1" }
func mixedBuilder(b bool) string {
	if b {
		return sqlmarker.Tag("SELECT 1")
	}
	return "SELECT 2"
}

func use(c conn, param string) {
	c.QueryRow(ctx, sqlmarker.Tag("SELECT 1"))     // ok: direct
	c.QueryRow(ctx, WrapQuery("p", "SELECT 1"))    // ok: probe alias
	c.QueryRow(ctx, taggedVar)                     // ok: package var
	c.QueryRow(ctx, taggedBuilder())               // ok: local builder
	local := sqlmarker.Tag("SELECT 1")
	c.Query(ctx, local)                            // ok: local var
	c.Query(ctx, twiceBuilder(true))               // ok: builder reused
	retagged := sqlmarker.Tag("SELECT 1")
	retagged = sqlmarker.Tag("SELECT 2")
	c.Query(ctx, retagged)                         // ok: tagged reassignment
	c.Exec(ctx, "SELECT 1")                        // bad: literal
	c.Exec(ctx, plainVar)                          // bad: package var
	c.Exec(ctx, plainBuilder())                    // bad: builder
	c.Exec(ctx, mixedBuilder(true))                // bad: one plain return
	q := "SELECT 1"
	c.Query(ctx, q)                                // bad: local literal
	c.Query(ctx, param)                            // bad: unresolvable
	c.Query(ctx, "SELECT " + param)                // bad: concatenation
	r := sqlmarker.Tag("SELECT 1")
	r = "SELECT 2"
	c.Query(ctx, r)                                // bad: plain reassignment
	a := sqlmarker.Tag("SELECT 1")
	a += " WHERE true"
	c.Query(ctx, a)                                // bad: appended to
	s := sqlmarker.Tag("SELECT 1")
	s = s
	c.Query(ctx, s)                                // bad: self-reassignment
	c.QueryRow(ctx, other.Tag("SELECT 1"))         // bad: not sqlmarker.Tag
	c.QueryRow(ctx, Tag("SELECT 1"))               // bad: unqualified Tag
	c.QueryRow(ctx, sqlmarker.Tag("-- c\nSELECT 1")) // bad: Tag is a no-op
	var b pgx.Batch
	b.Queue(sqlmarker.Tag("SELECT 1"))             // ok: batched
	b.Queue("SELECT 1")                            // bad: batched literal
	c.Prepare(ctx, "s", sqlmarker.Tag("SELECT 1")) // ok: prepared
	c.Prepare(ctx, "s", "SELECT 1")                // bad: prepared literal
	c.Other(ctx, "SELECT 1")                       // ignored: not SQL
	c.Exec("only one argument")                    // ignored: no SQL arg
}

func shadowed(c conn) {
	taggedBuilder := func() string { return "SELECT 2" }
	c.Query(ctx, taggedBuilder())                  // bad: shadowed builder
	WrapQuery := func(_, q string) string { return q }
	c.Query(ctx, WrapQuery("p", "SELECT 1"))       // bad: shadowed WrapQuery
	sqlmarker := plainMarker{}
	c.Query(ctx, sqlmarker.Tag("SELECT 1"))        // bad: shadowed package
}
`
	const otherSrc = `package fake

func useOther(c conn) {
	c.Query(ctx, taggedVar)                        // ok: package var
	c.Query(ctx, crossFileVar)                     // bad: reassigned elsewhere
	c.Query(ctx, taggedBuilder())                  // ok: builder elsewhere
}
`
	fset := token.NewFileSet()
	pkg := newSQLScanPackage(fset)
	// The calls the scanner must flag are the ones commented "bad".
	var want []string
	for _, file := range []struct{ name, src string }{
		{"fake.go", src}, {"other.go", otherSrc},
	} {
		f, err := parser.ParseFile(fset, file.name, file.src,
			parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", file.name, err)
		}
		pkg.add(file.name, f)
		for _, cg := range f.Comments {
			if strings.HasPrefix(cg.Text(), "bad:") {
				want = append(want, file.name+":"+
					strconv.Itoa(fset.Position(cg.Pos()).Line))
			}
		}
	}

	got := pkg.untaggedCalls()
	var lines []string
	for _, p := range got {
		// Each problem reads "<file>:<line> (<call>)"; keep the line.
		lines = append(lines, strings.SplitN(p, " ", 2)[0])
	}
	if len(want) == 0 ||
		strings.Join(lines, ",") != strings.Join(want, ",") {
		t.Errorf("flagged %v, want %v\nproblems: %v", lines, want, got)
	}
}

// parseSQLScanPackages parses every non-test Go file under root, grouped
// by directory, skipping the exempt files.
func parseSQLScanPackages(t *testing.T, root string) []*sqlScanPackage {
	t.Helper()

	byDir := map[string]*sqlScanPackage{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(path)
		if _, exempt := untaggedSQLExemptFiles[rel]; exempt {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		dir := filepath.Dir(path)
		pkg := byDir[dir]
		if pkg == nil {
			pkg = newSQLScanPackage(fset)
			byDir[dir] = pkg
		}
		pkg.add(rel, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk collector source: %v", err)
	}
	if len(byDir) == 0 {
		t.Fatal("found no collector source to scan")
	}

	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	pkgs := make([]*sqlScanPackage, 0, len(dirs))
	for _, d := range dirs {
		pkgs = append(pkgs, byDir[d])
	}
	return pkgs
}

func newSQLScanPackage(fset *token.FileSet) *sqlScanPackage {
	return &sqlScanPackage{
		fset:  fset,
		files: map[string]*ast.File{},
		vars:  map[string]ast.Expr{},
		funcs: map[string]*ast.FuncDecl{},

		pkgSpecs:  map[*ast.ValueSpec]bool{},
		reassigns: map[any][]sqlAssign{},
	}
}

// add records a file and its package-level variables, constants and
// functions. Methods are skipped: no SQL builder in the collector is a
// method, and resolving one would need type information.
func (p *sqlScanPackage) add(name string, f *ast.File) {
	p.files[name] = f
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				p.pkgSpecs[vs] = true
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						p.vars[n.Name] = vs.Values[i]
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil {
				p.funcs[d.Name.Name] = d
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		stmt, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range stmt.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if id.Obj != nil && id.Obj.Decl == stmt {
				// The declaring assignment, resolved separately.
				continue
			}
			// A package-level variable is keyed by name wherever it
			// is assigned, since the parser resolves it only within
			// its declaring file.
			key := any("pkg:" + id.Name)
			if id.Obj != nil {
				if vs, ok := id.Obj.Decl.(*ast.ValueSpec); !ok ||
					!p.pkgSpecs[vs] {
					key = id.Obj
				}
			}
			p.reassigns[key] = append(p.reassigns[key],
				sqlAssign{stmt: stmt, idx: i})
		}
		return true
	})
}

// untaggedCalls returns "file:line (call)" for every SQL call in the
// package whose statement cannot be shown to carry a marker.
func (p *sqlScanPackage) untaggedCalls() []string {
	names := make([]string, 0, len(p.files))
	for n := range p.files {
		names = append(names, n)
	}
	sort.Strings(names)

	var out []string
	for _, name := range names {
		ast.Inspect(p.files[name], func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			arg, ok := sqlCallMethods[sel.Sel.Name]
			if !ok || len(call.Args) <= arg {
				return true
			}
			if !p.isTagged(call.Args[arg], map[any]bool{}) {
				pos := p.fset.Position(call.Pos())
				out = append(out, name+":"+strconv.Itoa(pos.Line)+
					" ("+sel.Sel.Name+")")
			}
			return true
		})
	}
	return out
}

// isTagged reports whether expr is SQL that carries a marker. seen
// holds the builders and package-level variables on the current
// resolution path, guarding against one that, directly or not,
// resolves to itself.
func (p *sqlScanPackage) isTagged(expr ast.Expr, seen map[any]bool) bool {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return p.isTagged(e.X, seen)
	case *ast.CallExpr:
		switch fn := e.Fun.(type) {
		case *ast.SelectorExpr:
			// The parser leaves an imported package's name unresolved,
			// so a resolved qualifier is a local that shadows it.
			pkg, ok := fn.X.(*ast.Ident)
			return ok && pkg.Obj == nil &&
				markerFuncs[fn.Sel.Name] == pkg.Name &&
				tagsLiteral(fn.Sel.Name, e)
		case *ast.Ident:
			// A callee the parser resolved to anything but a function
			// declaration is a local that shadows the package-level
			// function of that name; one declared in another file of
			// the package is left unresolved.
			if fn.Obj != nil && fn.Obj.Kind != ast.Fun {
				return false
			}
			if fn.Name == "WrapQuery" {
				return true
			}
			return p.builderIsTagged(fn.Name, seen)
		}
		return false
	case *ast.Ident:
		return p.identIsTagged(e, seen)
	}
	return false
}

// tagsLiteral reports whether a marker call whose SQL is a string
// literal really marks it: sqlmarker.Tag returns SQL that does not start
// with a keyword unchanged, so the scanner checks its output rather than
// trusting the name. Any other argument is taken on trust.
func tagsLiteral(fn string, call *ast.CallExpr) bool {
	if fn != "Tag" || len(call.Args) != 1 {
		return true
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return true
	}
	sql, err := strconv.Unquote(lit.Value)
	return err == nil && strings.Contains(sqlmarker.Tag(sql), sqlmarker.Marker)
}

// identIsTagged resolves a local variable through its declaring
// assignment, or a package-level one through its declaration, and then
// requires every later assignment to the variable to be tagged too, so
// that a plain string assigned after the tagged one is caught.
func (p *sqlScanPackage) identIsTagged(id *ast.Ident, seen map[any]bool) bool {
	if id.Obj != nil {
		// Guard the variable itself, so that a reassignment which
		// refers back to it (q = q) ends rather than recursing.
		if seen[id.Obj] {
			return false
		}
		seen[id.Obj] = true
		defer delete(seen, id.Obj)
		switch decl := id.Obj.Decl.(type) {
		case *ast.AssignStmt:
			for i, lhs := range decl.Lhs {
				l, ok := lhs.(*ast.Ident)
				if ok && l.Name == id.Name && i < len(decl.Rhs) {
					return p.isTagged(decl.Rhs[i], seen) &&
						p.reassignsTagged(id.Obj, seen)
				}
			}
			return false
		case *ast.ValueSpec:
			for i, n := range decl.Names {
				if n.Name == id.Name && i < len(decl.Values) {
					key := any(id.Obj)
					if p.pkgSpecs[decl] {
						key = "pkg:" + id.Name
					}
					return p.isTagged(decl.Values[i], seen) &&
						p.reassignsTagged(key, seen)
				}
			}
			return false
		case *ast.Field:
			// A parameter: the scanner cannot see the callers.
			return false
		}
	}
	key := "var:" + id.Name
	if seen[key] {
		return false
	}
	seen[key] = true
	defer delete(seen, key)
	if v, ok := p.vars[id.Name]; ok {
		return p.isTagged(v, seen) &&
			p.reassignsTagged("pkg:"+id.Name, seen)
	}
	return false
}

// reassignsTagged reports whether every recorded assignment to the
// variable under key stores tagged SQL. A compound assignment such as
// += and a multi-value assignment from a call are never accepted.
func (p *sqlScanPackage) reassignsTagged(key any, seen map[any]bool) bool {
	for _, a := range p.reassigns[key] {
		if (a.stmt.Tok != token.ASSIGN && a.stmt.Tok != token.DEFINE) ||
			len(a.stmt.Lhs) != len(a.stmt.Rhs) ||
			!p.isTagged(a.stmt.Rhs[a.idx], seen) {
			return false
		}
	}
	return true
}

// builderIsTagged reports whether every return statement of the named
// package-level function returns tagged SQL.
func (p *sqlScanPackage) builderIsTagged(name string, seen map[any]bool) bool {
	key := "func:" + name
	if seen[key] {
		return false
	}
	// Only the active resolution path is guarded, so that sibling
	// returns of the same builder resolve independently.
	seen[key] = true
	defer delete(seen, key)
	fn, ok := p.funcs[name]
	if !ok || fn.Body == nil {
		return false
	}
	returns := 0
	tagged := true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		if len(ret.Results) == 0 || !p.isTagged(ret.Results[0], seen) {
			tagged = false
		}
		return true
	})
	return returns > 0 && tagged
}
