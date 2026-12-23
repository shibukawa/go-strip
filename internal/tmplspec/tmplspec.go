// Package tmplspec removes the "reflect method" penalty of text/template and
// html/template when every template of the program is known at build time.
//
// text/template evaluates {{.Name}} with reflect.Value.MethodByName(name)
// where name is not a constant. That single call makes the linker keep every
// exported method of every type that may be stored in an interface, which
// often costs hundreds of kilobytes or megabytes. The compiler, however,
// handles MethodByName("Const") precisely (R_USENAMEDMETHOD: keep only methods
// with that name). So if we know all identifiers that can appear in field or
// method position in the program's templates, we can replace the lookup with
// a switch over constant names.
//
// The rewrite is applied only if every reachable way of creating a template
// is understood: Parse with a constant or //go:embed string, ParseFS over an
// embed.FS, and Delims with constant arguments. Anything else (ParseFiles,
// ParseGlob, AddParseTree, templates built from run-time strings, method
// values of Parse, ...) makes it bail out.
package tmplspec

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template/parse"

	"golang.org/x/tools/go/packages"
)

// Result of the analysis.
type Result struct {
	Applicable bool
	Reasons    []string // why the rewrite is not applicable
	Sources    []string // template sources found
	Names      []string // identifiers used in field/method position
	Notes      []string // approximations made (upper bounds, skipped files)
	Overlay    map[string][]byte
}

// Summary returns a one-line description.
func (r *Result) Summary() string {
	if r == nil {
		return ""
	}
	if !r.Applicable {
		rs := r.Reasons
		if len(rs) > 5 {
			rs = append(rs[:5:5], fmt.Sprintf("... (%d more)", len(r.Reasons)-5))
		}
		return "template specialization: not applicable: " + strings.Join(rs, "; ")
	}
	return fmt.Sprintf("template specialization: %d template sources, %d method names %v", len(r.Sources), len(r.Names), r.Names)
}

// Reachable reports whether a function (linker symbol name) is in the binary.
type Reachable func(linkerName string) bool

var tmplPkgs = map[string]bool{"text/template": true, "html/template": true}

// Analyze inspects all packages. goroot locates text/template sources.
func Analyze(pkgs []*packages.Package, reachable Reachable, goroot string) *Result {
	a := &analyzer{res: &Result{}, reachable: reachable, names: map[string]bool{}}
	var all []*packages.Package
	packages.Visit(pkgs, nil, func(p *packages.Package) { all = append(all, p) })
	usesTemplate := false
	for _, p := range all {
		if p.PkgPath == "text/template" {
			usesTemplate = true
		}
	}
	if !usesTemplate {
		a.res.Reasons = append(a.res.Reasons, "text/template is not linked")
		return a.res
	}
	for _, p := range all {
		if tmplPkgs[p.PkgPath] || p.PkgPath == "text/template/parse" || p.TypesInfo == nil {
			continue
		}
		for _, f := range p.Syntax {
			a.file(p, f)
		}
	}
	if len(a.res.Reasons) > 0 {
		return a.res
	}
	// Parse all sources with every delimiter pair seen.
	delims := append([][2]string{{"", ""}}, a.delims...)
	for _, src := range a.srcs {
		ok := false
		var lastErr error
		for _, d := range delims {
			if err := a.collect(src.name, src.text, d[0], d[1]); err != nil {
				lastErr = err
				continue
			}
			ok = true
		}
		if !ok {
			if src.optional {
				a.res.Notes = append(a.res.Notes, fmt.Sprintf("%s: skipped, not a template (%v)", src.where, lastErr))
				a.res.Sources = slices.DeleteFunc(a.res.Sources, func(w string) bool { return w == src.where })
				continue
			}
			a.res.Reasons = append(a.res.Reasons, fmt.Sprintf("%s: cannot parse template: %v", src.where, lastErr))
		}
	}
	if len(a.res.Reasons) > 0 {
		return a.res
	}
	for n := range a.names {
		if token.IsExported(n) {
			a.res.Names = append(a.res.Names, n)
		}
	}
	sort.Strings(a.res.Names)
	ov, err := overlay(goroot, a.res.Names)
	if err != nil {
		a.res.Reasons = append(a.res.Reasons, err.Error())
		return a.res
	}
	a.res.Overlay = ov
	a.res.Applicable = true
	return a.res
}

type source struct {
	name, text, where string
	// optional: selected only by a non-constant ParseFS pattern. If it
	// is not a template, ParseFS fails on it and it defines nothing, so it
	// is skipped instead of making the rewrite inapplicable.
	optional bool
}

// addSource records a template source once (the same embedded file may be
// selected by several ParseFS calls).
func (a *analyzer) addSource(s source) {
	for i, o := range a.srcs {
		if o.where == s.where {
			a.srcs[i].optional = o.optional && s.optional
			return
		}
	}
	a.srcs = append(a.srcs, s)
	a.res.Sources = append(a.res.Sources, s.where)
}

type analyzer struct {
	res       *Result
	reachable Reachable
	srcs      []source
	delims    [][2]string
	names     map[string]bool
}

func (a *analyzer) bail(p *packages.Package, pos token.Pos, format string, args ...any) {
	a.res.Reasons = append(a.res.Reasons, fmt.Sprintf("%s: %s", p.Fset.Position(pos), fmt.Sprintf(format, args...)))
}

// templateFunc returns the name of a text/template or html/template function
// or *Template method referenced by id, e.g. "Parse" or "ParseFS".
func templateFunc(info *types.Info, id *ast.Ident) string {
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || !tmplPkgs[fn.Pkg().Path()] {
		return ""
	}
	return fn.Name()
}

func (a *analyzer) file(p *packages.Package, f *ast.File) {
	// Enclosing function for reachability.
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		defer func() { stack = append(stack, n) }()
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		name := templateFunc(p.TypesInfo, id)
		switch name {
		case "Parse", "ParseFS", "ParseFiles", "ParseGlob", "AddParseTree", "Delims":
		default:
			return true
		}
		if !a.siteReachable(p, stack) {
			return true
		}
		call := enclosingCall(stack, id)
		if call == nil {
			a.bail(p, id.Pos(), "%s used as a function value", name)
			return true
		}
		switch name {
		case "Parse":
			if len(call.Args) != 1 {
				a.bail(p, call.Pos(), "unexpected Parse call")
				return true
			}
			text, where, ok := a.stringValue(p, f, call.Args[0])
			if !ok {
				if a.readFileSources(p, f, call.Args[0]) {
					return true
				}
				a.bail(p, call.Args[0].Pos(), "template text %s is not known at build time", types.ExprString(call.Args[0]))
				return true
			}
			a.addSource(source{name: where, text: text, where: where})
		case "ParseFS":
			a.parseFS(p, f, call)
		case "Delims":
			if len(call.Args) != 2 {
				return true
			}
			l, _, ok1 := a.stringValue(p, f, call.Args[0])
			r, _, ok2 := a.stringValue(p, f, call.Args[1])
			if !ok1 || !ok2 {
				a.bail(p, call.Pos(), "Delims with non-constant arguments (%s, %s)", types.ExprString(call.Args[0]), types.ExprString(call.Args[1]))
				return true
			}
			a.delims = append(a.delims, [2]string{l, r})
		default:
			a.bail(p, call.Pos(), "%s reads templates at run time", name)
		}
		return true
	})
}

func enclosingCall(stack []ast.Node, id *ast.Ident) *ast.CallExpr {
	// id is the Sel of a SelectorExpr (or an Ident) that is call.Fun.
	var fun ast.Node = id
	i := len(stack) - 1
	if i >= 0 {
		if se, ok := stack[i].(*ast.SelectorExpr); ok && se.Sel == id {
			fun = se
			i--
		}
	}
	if i >= 0 {
		if c, ok := stack[i].(*ast.CallExpr); ok && c.Fun == fun {
			return c
		}
	}
	return nil
}

// siteReachable checks whether the enclosing top-level declaration is in the
// binary. Package-level initializers are always considered reachable.
func (a *analyzer) siteReachable(p *packages.Package, stack []ast.Node) bool {
	if a.reachable == nil {
		return true
	}
	for _, n := range stack {
		fd, ok := n.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fd.Type.TypeParams != nil {
			return true
		}
		pkg := p.PkgPath
		if p.Name == "main" {
			pkg = "main"
		}
		name := pkg + "." + fd.Name.Name
		if fd.Name.Name == "init" {
			return true
		}
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			t := fd.Recv.List[0].Type
			ptr := false
			if st, ok := t.(*ast.StarExpr); ok {
				t, ptr = st.X, true
			}
			if ix, ok := t.(*ast.IndexExpr); ok {
				_ = ix
				return true // generic receiver
			}
			if ix, ok := t.(*ast.IndexListExpr); ok {
				_ = ix
				return true
			}
			tn := ""
			if id, ok := t.(*ast.Ident); ok {
				tn = id.Name
			}
			if ptr {
				name = fmt.Sprintf("%s.(*%s).%s", pkg, tn, fd.Name.Name)
			} else {
				name = fmt.Sprintf("%s.%s.%s", pkg, tn, fd.Name.Name)
			}
		}
		return a.reachable(name)
	}
	return true
}

// stringValue resolves a string known at build time: a constant, or a
// variable initialized by //go:embed (string or []byte, possibly converted).
func (a *analyzer) stringValue(p *packages.Package, f *ast.File, e ast.Expr) (string, string, bool) {
	if tv, ok := p.TypesInfo.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value), p.Fset.Position(e.Pos()).String(), true
	}
	// string(x) conversion
	if c, ok := e.(*ast.CallExpr); ok && len(c.Args) == 1 {
		if tv, ok := p.TypesInfo.Types[c.Fun]; ok && tv.IsType() {
			return a.stringValue(p, f, c.Args[0])
		}
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return "", "", false
	}
	v, ok := p.TypesInfo.Uses[id].(*types.Var)
	if !ok {
		return "", "", false
	}
	files, dir, ok := embedFiles(p, v)
	if !ok || len(files) != 1 {
		return "", "", false
	}
	if assignedElsewhere(p, v) {
		return "", "", false
	}
	data, err := os.ReadFile(filepath.Join(dir, files[0]))
	if err != nil {
		return "", "", false
	}
	return string(data), filepath.Join(dir, files[0]), true
}

func (a *analyzer) parseFS(p *packages.Package, f *ast.File, call *ast.CallExpr) {
	// ParseFS(fsys, patterns...) or t.ParseFS(fsys, patterns...)
	if len(call.Args) < 2 || call.Ellipsis.IsValid() {
		a.bail(p, call.Pos(), "unsupported ParseFS call")
		return
	}
	id, ok := call.Args[0].(*ast.Ident)
	var v *types.Var
	if ok {
		v, _ = p.TypesInfo.Uses[id].(*types.Var)
	}
	if v == nil {
		a.bail(p, call.Args[0].Pos(), "ParseFS file system %s is not an embed.FS variable", types.ExprString(call.Args[0]))
		return
	}
	files, dir, ok := embedFiles(p, v)
	if !ok || assignedElsewhere(p, v) {
		a.bail(p, call.Args[0].Pos(), "ParseFS file system %s is not an embed.FS variable that is never reassigned", v.Name())
		return
	}
	// Each pattern selects files by glob. A pattern that is not known at
	// build time selects any file of the embed.FS (whose contents are fixed
	// at build time) whose path starts with the pattern's constant prefix
	// (pfx + x), which is an upper bound: extra files only add names.
	type sel struct {
		glob   string // constant pattern
		prefix string // upper bound: any file with this prefix
		dyn    bool
	}
	var sels []sel
	for _, arg := range call.Args[1:] {
		if s, _, ok := a.stringValue(p, f, arg); ok {
			sels = append(sels, sel{glob: s})
			continue
		}
		pfx := constPrefix(p, arg)
		sels = append(sels, sel{prefix: pfx, dyn: true})
		what := types.ExprString(arg)
		if pfx != "" {
			what += fmt.Sprintf(" (prefix %q)", pfx)
		}
		a.res.Notes = append(a.res.Notes, fmt.Sprintf("%s: ParseFS pattern %s is not constant; using every matching file embedded in %s as an upper bound", p.Fset.Position(arg.Pos()), what, v.Name()))
	}
	n := 0
	for _, file := range files {
		byConst, byDyn := false, false
		for _, s := range sels {
			if s.dyn {
				byDyn = byDyn || strings.HasPrefix(file, s.prefix)
			} else if m, _ := path.Match(s.glob, file); m {
				byConst = true
			}
		}
		if !byConst && !byDyn {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			a.bail(p, call.Pos(), "%v", err)
			return
		}
		where := filepath.Join(dir, file)
		a.addSource(source{name: path.Base(file), text: string(data), where: where, optional: !byConst})
		n++
	}
	if n == 0 {
		dyn := false
		for _, s := range sels {
			dyn = dyn || s.dyn
		}
		if !dyn {
			a.bail(p, call.Pos(), "ParseFS patterns match no embedded file")
		}
	}
}

// readFileSources handles Parse(string(b)) where b is assigned once from
// fsys.ReadFile(name) or fs.ReadFile(fsys, name) of an embed.FS variable: the
// template text is one of the embedded files (that file if name is
// constant, any of them otherwise; a file that is not a template makes Parse
// fail and define nothing, so it is skipped then).
func (a *analyzer) readFileSources(p *packages.Package, f *ast.File, e ast.Expr) bool {
	// string(b)
	c, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(c.Args) != 1 {
		return false
	}
	if tv, ok := p.TypesInfo.Types[c.Fun]; !ok || !tv.IsType() {
		return false
	}
	id, ok := ast.Unparen(c.Args[0]).(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := p.TypesInfo.Uses[id].(*types.Var)
	if !ok || b.Parent() == b.Pkg().Scope() {
		return false
	}
	// The single assignment of b.
	var rhs ast.Expr
	n := 0
	ast.Inspect(f, func(nd ast.Node) bool {
		as, ok := nd.(*ast.AssignStmt)
		if !ok {
			if u, ok := nd.(*ast.UnaryExpr); ok && u.Op == token.AND {
				if x, ok := u.X.(*ast.Ident); ok && p.TypesInfo.ObjectOf(x) == b {
					n += 2 // address taken: may be written anywhere
				}
			}
			return true
		}
		for i, l := range as.Lhs {
			lid, ok := l.(*ast.Ident)
			if !ok || p.TypesInfo.ObjectOf(lid) != b {
				continue
			}
			n++
			if len(as.Rhs) == 1 && i == 0 {
				rhs = as.Rhs[0]
			}
		}
		return true
	})
	if n != 1 || rhs == nil {
		return false
	}
	rc, ok := ast.Unparen(rhs).(*ast.CallExpr)
	if !ok {
		return false
	}
	var fsExpr, nameExpr ast.Expr
	switch fun := rc.Fun.(type) {
	case *ast.SelectorExpr:
		obj, _ := p.TypesInfo.Uses[fun.Sel].(*types.Func)
		if obj == nil || obj.Name() != "ReadFile" || obj.Pkg() == nil {
			return false
		}
		switch obj.Pkg().Path() {
		case "embed": // fsys.ReadFile(name)
			if len(rc.Args) != 1 {
				return false
			}
			fsExpr, nameExpr = fun.X, rc.Args[0]
		case "io/fs": // fs.ReadFile(fsys, name)
			if len(rc.Args) != 2 {
				return false
			}
			fsExpr, nameExpr = rc.Args[0], rc.Args[1]
		default:
			return false
		}
	default:
		return false
	}
	fid, ok := ast.Unparen(fsExpr).(*ast.Ident)
	if !ok {
		return false
	}
	v, _ := p.TypesInfo.Uses[fid].(*types.Var)
	if v == nil {
		return false
	}
	files, dir, ok := embedFiles(p, v)
	if !ok || assignedElsewhere(p, v) {
		return false
	}
	name, _, constName := a.stringValue(p, f, nameExpr)
	if !constName {
		a.res.Notes = append(a.res.Notes, fmt.Sprintf("%s: ReadFile name %s is not constant; using every file embedded in %s as an upper bound", p.Fset.Position(nameExpr.Pos()), types.ExprString(nameExpr), v.Name()))
	}
	found := false
	for _, file := range files {
		if constName && file != name {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			a.bail(p, rc.Pos(), "%v", err)
			return true
		}
		where := filepath.Join(dir, file)
		a.addSource(source{name: path.Base(file), text: string(data), where: where, optional: !constName})
		found = true
	}
	if constName && !found {
		a.bail(p, rc.Pos(), "ReadFile(%s, %q): no such embedded file", v.Name(), name)
	}
	return true
}

// constPrefix returns the constant leading part of a string expression built
// with +, such as "templates/" + name. path.Join is not used: it cleans "..",
// so its result need not start with its first argument.
func constPrefix(p *packages.Package, e ast.Expr) string {
	if tv, ok := p.TypesInfo.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	be, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || be.Op != token.ADD {
		return ""
	}
	pfx := constPrefix(p, be.X)
	// A glob metacharacter in the prefix would not match literally.
	if i := strings.IndexAny(pfx, "*?[\\"); i >= 0 {
		pfx = pfx[:i]
	}
	return pfx
}

// assignedElsewhere reports whether v is assigned after declaration.
func assignedElsewhere(p *packages.Package, v *types.Var) bool {
	found := false
	for _, f := range p.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, l := range n.Lhs {
					if id, ok := l.(*ast.Ident); ok && p.TypesInfo.Uses[id] == v {
						found = true
					}
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					if id, ok := n.X.(*ast.Ident); ok && p.TypesInfo.Uses[id] == v {
						found = true
					}
				}
			}
			return !found
		})
	}
	return found
}

// embedFiles returns the files (slash-separated, relative to dir) embedded
// into package variable v by //go:embed.
func embedFiles(p *packages.Package, v *types.Var) ([]string, string, bool) {
	if v.Parent() != v.Pkg().Scope() {
		return nil, "", false
	}
	for i, f := range p.Syntax {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				for _, n := range vs.Names {
					if p.TypesInfo.Defs[n] != v {
						continue
					}
					doc := vs.Doc
					if doc == nil && len(gd.Specs) == 1 {
						doc = gd.Doc
					}
					pats := embedPatterns(doc)
					if len(pats) == 0 {
						return nil, "", false
					}
					dir := filepath.Dir(p.CompiledGoFiles[i])
					files, ok := expandEmbed(dir, pats)
					return files, dir, ok
				}
			}
		}
	}
	return nil, "", false
}

func embedPatterns(doc *ast.CommentGroup) []string {
	if doc == nil {
		return nil
	}
	var out []string
	for _, c := range doc.List {
		rest, ok := strings.CutPrefix(c.Text, "//go:embed")
		if !ok {
			continue
		}
		for _, f := range splitQuoted(rest) {
			out = append(out, f)
		}
	}
	return out
}

func splitQuoted(s string) []string {
	var out []string
	s = strings.TrimSpace(s)
	for s != "" {
		if s[0] == '"' || s[0] == '`' {
			q, err := strconv.QuotedPrefix(s)
			if err != nil {
				return out
			}
			u, _ := strconv.Unquote(q)
			out = append(out, u)
			s = strings.TrimSpace(s[len(q):])
			continue
		}
		i := strings.IndexAny(s, " \t")
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i])
		s = strings.TrimSpace(s[i:])
	}
	return out
}

// expandEmbed implements //go:embed pattern matching (approximately: a
// superset is fine because extra files only add names).
func expandEmbed(dir string, pats []string) ([]string, bool) {
	seen := map[string]bool{}
	var out []string
	add := func(rel string) {
		rel = filepath.ToSlash(rel)
		if !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	for _, pat := range pats {
		all := false
		if p, ok := strings.CutPrefix(pat, "all:"); ok {
			pat, all = p, true
		}
		matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pat)))
		if err != nil || len(matches) == 0 {
			return nil, false
		}
		for _, m := range matches {
			st, err := os.Stat(m)
			if err != nil {
				return nil, false
			}
			if !st.IsDir() {
				rel, _ := filepath.Rel(dir, m)
				add(rel)
				continue
			}
			filepath.WalkDir(m, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				base := d.Name()
				if p != m && !all && (strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if !d.IsDir() {
					rel, _ := filepath.Rel(dir, p)
					add(rel)
				}
				return nil
			})
		}
	}
	sort.Strings(out)
	return out, true
}

// collect parses text and records identifiers in field position.
func (a *analyzer) collect(name, text, left, right string) error {
	trees := map[string]*parse.Tree{}
	t := parse.New(name)
	t.Mode = parse.SkipFuncCheck
	if _, err := t.Parse(text, left, right, trees); err != nil {
		return err
	}
	var err error
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		if n == nil || err != nil {
			return
		}
		switch n := n.(type) {
		case *parse.ListNode:
			if n == nil {
				return
			}
			for _, c := range n.Nodes {
				walk(c)
			}
		case *parse.ActionNode:
			walk(n.Pipe)
		case *parse.PipeNode:
			if n == nil {
				return
			}
			for _, d := range n.Decl {
				walk(d)
			}
			for _, c := range n.Cmds {
				walk(c)
			}
		case *parse.CommandNode:
			for _, c := range n.Args {
				walk(c)
			}
		case *parse.FieldNode:
			for _, id := range n.Ident {
				a.names[id] = true
			}
		case *parse.ChainNode:
			walk(n.Node)
			for _, id := range n.Field {
				a.names[id] = true
			}
		case *parse.VariableNode:
			for _, id := range n.Ident[1:] {
				a.names[id] = true
			}
		case *parse.IfNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.RangeNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.WithNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.TemplateNode:
			walk(n.Pipe)
		case *parse.TextNode, *parse.CommentNode, *parse.DotNode, *parse.NilNode,
			*parse.BoolNode, *parse.NumberNode, *parse.StringNode, *parse.IdentifierNode,
			*parse.BreakNode, *parse.ContinueNode:
		default:
			err = fmt.Errorf("unknown template node %T", n)
		}
	}
	for _, tr := range trees {
		walk(tr.Root)
	}
	return err
}

const anchor = "ptr.MethodByName(fieldName)"

// OverlayFor returns the overlay restricting lookups to names.
func OverlayFor(goroot string, names []string) (map[string][]byte, error) {
	return overlay(goroot, names)
}

// overlay rewrites text/template's method lookup.
func overlay(goroot string, names []string) (map[string][]byte, error) {
	dir := filepath.Join(goroot, "src", "text", "template")
	exec := filepath.Join(dir, "exec.go")
	src, err := os.ReadFile(exec)
	if err != nil {
		return nil, err
	}
	if strings.Count(string(src), anchor) != 1 {
		return nil, fmt.Errorf("text/template/exec.go: lookup %q not found (unsupported Go version?)", anchor)
	}
	out := strings.Replace(string(src), anchor, "gotreeshakeMethodByName(ptr, fieldName)", 1)
	var b strings.Builder
	b.WriteString(`// Code generated by go-treeshake (template specialization). DO NOT EDIT.

package template

import "reflect"

// gotreeshakeMethodByName looks up only the method names that occur in the
// program's templates. Constant arguments let the linker keep only methods
// with these names instead of every exported method of every type.
func gotreeshakeMethodByName(v reflect.Value, name string) reflect.Value {
	switch name {
`)
	for _, n := range names {
		fmt.Fprintf(&b, "\tcase %q:\n\t\treturn v.MethodByName(%q)\n", n, n)
	}
	b.WriteString("\t}\n\treturn reflect.Value{}\n}\n")
	return map[string][]byte{
		exec: []byte(out),
		filepath.Join(dir, "gotreeshake_methods.go"): []byte(b.String()),
	}, nil
}
