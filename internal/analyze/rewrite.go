package analyze

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
)

type edit struct {
	start, end int
	text       string
}

func rewriteFile(path string, src []byte, units []*unit) ([]byte, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	tf := fset.File(af.Pos())
	off := func(p token.Pos) int { return tf.Offset(p) }
	pkgName := units[0].pkg
	tp := typesByPath[pkgName]
	if tp == nil || tp.Types == nil {
		return nil, fmt.Errorf("no type information for %s", pkgName)
	}

	// Import bookkeeping for printing types.
	importName := map[string]string{} // path -> local name
	for _, is := range af.Imports {
		p, _ := strconv.Unquote(is.Path.Value)
		if is.Name != nil {
			if is.Name.Name != "_" && is.Name.Name != "." {
				importName[p] = is.Name.Name
			}
		} else if ip := tp.Imports[p]; ip != nil {
			importName[p] = ip.Name
		}
	}
	added := map[string]string{}
	qual := func(p *types.Package) string {
		if p == tp.Types {
			return ""
		}
		if n, ok := importName[p.Path()]; ok {
			return n
		}
		if n, ok := added[p.Path()]; ok {
			return n
		}
		n := fmt.Sprintf("_gotreeshake%d", len(added))
		added[p.Path()] = n
		return n
	}
	typeOf := func(name string) (string, error) {
		obj := tp.Types.Scope().Lookup(name)
		if obj == nil {
			return "", fmt.Errorf("no object %s", name)
		}
		aliases := map[*types.TypeName]string{}
		if err := nameable(obj.Type(), tp.Types, aliases); err != nil {
			return "", err
		}
		ts := types.TypeString(obj.Type(), qual)
		for tn, alias := range aliases {
			q := qual(tn.Pkg())
			ts = replaceIdent(ts, q+"."+tn.Name(), q+"."+alias)
			decl := typesByPath[tn.Pkg().Path()]
			file := decl.Fset.Position(tn.Pos()).Filename
			if aliasRequests[file] == nil {
				aliasRequests[file] = map[string]bool{}
			}
			aliasRequests[file][fmt.Sprintf("type %s = %s", alias, tn.Name())] = true
		}
		return ts, nil
	}

	// Units are matched by name (vars) and ordinal (init funcs) so that
	// they can be applied to the pristine file.
	removedVar := map[string]bool{}
	removedInit := map[int]bool{}
	for _, u := range units {
		if u.kind == unitInit {
			removedInit[u.initIdx] = true
			continue
		}
		for _, n := range u.names {
			removedVar[n] = true
		}
	}
	initIdx := 0

	var edits []edit
	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil || d.Name.Name != "init" || d.Body == nil {
				continue
			}
			idx := initIdx
			initIdx++
			if removedInit[idx] {
				s, e := off(d.Body.Lbrace), off(d.Body.Rbrace)+1
				nl := bytes.Count(src[s:e], []byte("\n"))
				edits = append(edits, edit{s, e, "{" + strings.Repeat("\n", nl) + "}"})
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, sp := range d.Specs {
				vs := sp.(*ast.ValueSpec)
				var rm map[int]bool
				for i, n := range vs.Names {
					if removedVar[n.Name] && len(vs.Values) > 0 {
						if rm == nil {
							rm = map[int]bool{}
						}
						rm[i] = true
					}
				}
				if rm == nil {
					continue
				}
				text, err := respec(vs, rm, src, off, typeOf, d.Lparen.IsValid())
				if err != nil {
					return nil, fmt.Errorf("var %s: %w", vs.Names[0].Name, err)
				}
				s, e := off(vs.Pos()), off(vs.End())
				nl := bytes.Count(src[s:e], []byte("\n")) - strings.Count(text, "\n")
				if nl > 0 {
					text += strings.Repeat("\n", nl)
				}
				edits = append(edits, edit{s, e, text})
			}
		}
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("nothing to edit")
	}
	out := applyEdits(src, edits)
	// New imports go on the package clause line to keep line numbers.
	if len(added) > 0 {
		var paths []string
		for p := range added {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		var b strings.Builder
		for _, p := range paths {
			fmt.Fprintf(&b, "; import %s %q", added[p], p)
		}
		pos := off(af.Name.End())
		out = applyEdits(out, []edit{{pos, pos, b.String()}})
	}
	return blankUnusedImports(path, out)
}

func applyEdits(src []byte, edits []edit) []byte {
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := append([]byte(nil), src...)
	for _, e := range edits {
		out = append(out[:e.start], append([]byte(e.text), out[e.end:]...)...)
	}
	return out
}

// respec rewrites a value spec, dropping the initial values of removed names.
func respec(vs *ast.ValueSpec, rm map[int]bool, src []byte, off func(token.Pos) int, typeOf func(string) (string, error), grouped bool) (string, error) {
	text := func(n ast.Node) string { return string(src[off(n.Pos()):off(n.End())]) }
	var declType string
	if vs.Type != nil {
		declType = text(vs.Type)
	}
	tyFor := func(name string) (string, error) {
		if declType != "" {
			return declType, nil
		}
		return typeOf(name)
	}
	var parts []string
	if len(vs.Values) != len(vs.Names) {
		// var a, b = f(): all names are removed together.
		for _, n := range vs.Names {
			if n.Name == "_" {
				continue
			}
			t, err := tyFor(n.Name)
			if err != nil {
				return "", err
			}
			parts = append(parts, n.Name+" "+t)
		}
	} else {
		for i, n := range vs.Names {
			if rm[i] {
				t, err := tyFor(n.Name)
				if err != nil {
					return "", err
				}
				parts = append(parts, n.Name+" "+t)
				continue
			}
			p := n.Name
			if declType != "" {
				p += " " + declType
			}
			parts = append(parts, p+" = "+text(vs.Values[i]))
		}
	}
	if len(parts) == 0 {
		return "_ = 0", nil
	}
	sep := "\nvar "
	if grouped {
		sep = "\n"
	}
	return strings.Join(parts, sep), nil
}

// aliasRequests collects exported aliases to add for unexported types of
// other packages: declaring file -> alias declarations. Filled by
// rewriteFile, applied by regenerate.
var aliasRequests = map[string]map[string]bool{}

// AliasPrefix is prepended to an unexported type name to form its alias.
const AliasPrefix = "Gotreeshake_"

// nameable checks that t can be spelled in package from. Unexported named
// types of other packages are allowed when they are declared at package
// level and not generic: an exported alias is added next to them and
// recorded in aliases (type -> alias name).
func nameable(t types.Type, from *types.Package, aliases map[*types.TypeName]string) error {
	var err error
	var walk func(t types.Type)
	seen := map[types.Type]bool{}
	walk = func(t types.Type) {
		if err != nil || seen[t] {
			return
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.Named:
			obj := t.Obj()
			if obj.Pkg() != nil && obj.Pkg() != from {
				if !obj.Exported() {
					tp := typesByPath[obj.Pkg().Path()]
					if t.TypeParams() != nil || obj.Parent() != obj.Pkg().Scope() || tp == nil || aliases == nil {
						err = fmt.Errorf("type %s is unexported", t)
						return
					}
					aliases[obj] = AliasPrefix + obj.Name()
				}
				if !importable(from.Path(), obj.Pkg().Path()) {
					err = fmt.Errorf("type %s is in a non-importable package", t)
					return
				}
			}
			if obj.Parent() != nil && obj.Parent() != obj.Pkg().Scope() && obj.Pkg() == from {
				err = fmt.Errorf("type %s is function-local", t)
				return
			}
			if ta := t.TypeArgs(); ta != nil {
				for i := 0; i < ta.Len(); i++ {
					walk(ta.At(i))
				}
			}
		case *types.Alias:
			walk(types.Unalias(t))
		case *types.Pointer:
			walk(t.Elem())
		case *types.Slice:
			walk(t.Elem())
		case *types.Array:
			walk(t.Elem())
		case *types.Map:
			walk(t.Key())
			walk(t.Elem())
		case *types.Chan:
			walk(t.Elem())
		case *types.Signature:
			for i := 0; i < t.Params().Len(); i++ {
				walk(t.Params().At(i).Type())
			}
			for i := 0; i < t.Results().Len(); i++ {
				walk(t.Results().At(i).Type())
			}
		case *types.Struct:
			for i := 0; i < t.NumFields(); i++ {
				walk(t.Field(i).Type())
			}
		case *types.Interface:
			for i := 0; i < t.NumMethods(); i++ {
				walk(t.Method(i).Type())
			}
		}
	}
	walk(t)
	return err
}

// importable implements the internal/ and vendor/ visibility rules.
func importable(from, to string) bool {
	check := func(elem string) bool {
		i := strings.LastIndex(to, "/"+elem+"/")
		if i < 0 {
			if strings.HasPrefix(to, elem+"/") {
				i = 0
			} else if strings.HasSuffix(to, "/"+elem) {
				i = len(to) - len(elem) - 1
			} else {
				return true
			}
		}
		parent := to[:max(i, 0)]
		return parent == "" && !strings.Contains(from, ".") && !strings.HasPrefix(from, "vendor/") && from != "main" ||
			parent != "" && (from == parent || strings.HasPrefix(from, parent+"/"))
	}
	if strings.HasPrefix(to, "vendor/") {
		return !strings.Contains(strings.SplitN(from, "/", 2)[0], ".")
	}
	return check("internal")
}

// blankUnusedImports turns imports that are no longer referenced into blank
// imports (keeping package initialization order and side effects intact).
func blankUnusedImports(path string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("rewritten file does not parse: %w", err)
	}
	tf := fset.File(af.Pos())
	used := map[string]bool{}
	ast.Inspect(af, func(n ast.Node) bool {
		if se, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	var edits []edit
	for _, is := range af.Imports {
		p, _ := strconv.Unquote(is.Path.Value)
		if p == "C" || p == "unsafe" && false {
			continue
		}
		name := ""
		if is.Name != nil {
			name = is.Name.Name
		} else {
			name = guessPkgName(p)
		}
		if name == "_" || name == "." || used[name] {
			continue
		}
		if is.Name == nil {
			if ip := typesImportName(p); ip != "" && used[ip] {
				continue
			}
			pos := tf.Offset(is.Path.Pos())
			edits = append(edits, edit{pos, pos, "_ "})
		} else {
			edits = append(edits, edit{tf.Offset(is.Name.Pos()), tf.Offset(is.Name.End()), "_"})
		}
	}
	if len(edits) == 0 {
		return src, nil
	}
	return applyEdits(src, edits), nil
}

func typesImportName(path string) string {
	for _, p := range typesByPath {
		if p.PkgPath == path {
			return p.Name
		}
	}
	return ""
}

func guessPkgName(path string) string {
	if n := typesImportName(path); n != "" {
		return n
	}
	i := strings.LastIndex(path, "/")
	return path[i+1:]
}

// replaceIdent replaces whole-identifier occurrences of old in s.
func replaceIdent(s, old, new string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, old)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(old)
		if end < len(s) && (s[end] == '_' || s[end] >= '0' && s[end] <= '9' || s[end] >= 'a' && s[end] <= 'z' || s[end] >= 'A' && s[end] <= 'Z') {
			b.WriteString(s[:end])
			s = s[end:]
			continue
		}
		b.WriteString(s[:i])
		b.WriteString(new)
		s = s[end:]
	}
}
