package analyze

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"
)

// unitKind distinguishes removable initialization units.
type unitKind int

const (
	unitVar  unitKind = iota // package-level var spec initializer
	unitInit                 // explicit func init()
)

// unit is one piece of initialization code that may be removed as a whole.
type unit struct {
	kind    unitKind
	pkg     string // linker package path ("main" for main packages)
	file    string // absolute path of the source file
	synth   string // name of synthetic analysis function (unitVar)
	names   []string
	nameIdx []int // indices into spec.Names (unitVar)
	initIdx int   // ordinal of func init in file order (unitInit)
	// checkVars are the variables (linker names) that must vanish from the
	// binary once the unit is removed.
	checkVars  []string
	line       int  // source line of the declaration
	keepNote   bool // annotated with //go-treeshake:keep
	rewriteErr string
	// Source offsets (filled from parsing)
	specStart, specEnd int // byte range of the ValueSpec (unitVar) or FuncDecl body (unitInit)
}

func (u *unit) String() string {
	if u.kind == unitInit {
		return fmt.Sprintf("%s: func init #%d (%s)", u.pkg, u.initIdx, filepath.Base(u.file))
	}
	return fmt.Sprintf("%s: var %s", u.pkg, strings.Join(u.names, ", "))
}

// srcFile holds a (possibly already rewritten) source file.
type srcFile struct {
	path  string
	pkg   string
	src   []byte // current contents (after previous rewrites)
	units []*unit
}

// linkerPkgPath maps a package to the path the linker uses in symbol names.
func linkerPkgPath(p *packages.Package) string {
	if p.Name == "main" {
		return "main"
	}
	return p.PkgPath
}

// prepareSynthetic parses the given files and appends one synthetic function
// per package-level initialized variable spec, so that the SSA builder gives us
// a function containing exactly that initializer:
//
//	var a, b = f()   =>   func _gotreeshake_v12() { a, b = f() }
//
// Explicit init functions need no synthetic counterpart.
func prepareSynthetic(fset *token.FileSet, f *srcFile, counter *int) ([]byte, error) {
	af, err := parser.ParseFile(fset, f.path, f.src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	tf := fset.File(af.Pos())
	line := func(p token.Pos) int { return tf.Line(p) }
	off := func(p token.Pos) int { return tf.Offset(p) }
	var buf bytes.Buffer
	buf.Write(f.src)
	buf.WriteString("\n\n// Code appended by go-treeshake for analysis only.\n")
	initIdx := 0
	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" && d.Body != nil {
				f.units = append(f.units, &unit{
					kind: unitInit, pkg: f.pkg, file: f.path, initIdx: initIdx,
					specStart: off(d.Body.Lbrace), specEnd: off(d.Body.Rbrace) + 1,
					line: line(d.Pos()), keepNote: hasKeep(d.Doc),
				})
				initIdx++
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, sp := range d.Specs {
				vs := sp.(*ast.ValueSpec)
				if len(vs.Values) == 0 {
					continue
				}
				emit := func(idx []int, lhs []string, rhs string) {
					*counter++
					name := fmt.Sprintf("_gotreeshake_v%d", *counter)
					fmt.Fprintf(&buf, "func %s() { %s = %s }\n", name, strings.Join(lhs, ", "), rhs)
					f.units = append(f.units, &unit{
						kind: unitVar, pkg: f.pkg, file: f.path, synth: name,
						names: lhs, nameIdx: idx,
						specStart: off(vs.Pos()), specEnd: off(vs.End()),
						line:     line(vs.Pos()),
						keepNote: hasKeep(vs.Doc) || hasKeep(vs.Comment) || len(d.Specs) == 1 && hasKeep(d.Doc),
					})
				}
				if len(vs.Values) == len(vs.Names) {
					for i, n := range vs.Names {
						if n.Name == "_" {
							continue
						}
						v := vs.Values[i]
						emit([]int{i}, []string{n.Name}, string(f.src[off(v.Pos()):off(v.End())]))
					}
				} else if len(vs.Values) == 1 {
					var lhs []string
					var idx []int
					blankOnly := true
					for i, n := range vs.Names {
						lhs = append(lhs, n.Name)
						idx = append(idx, i)
						if n.Name != "_" {
							blankOnly = false
						}
					}
					if blankOnly {
						continue
					}
					v := vs.Values[0]
					emit(idx, lhs, string(f.src[off(v.Pos()):off(v.End())]))
				}
			}
		}
	}
	return buf.Bytes(), nil
}

// KeepDirective marks a var spec or func init that go-treeshake must not remove.
const KeepDirective = "//go-treeshake:keep"

func hasKeep(cg *ast.CommentGroup) bool {
	if cg == nil {
		return false
	}
	for _, c := range cg.List {
		if strings.HasPrefix(c.Text, KeepDirective) {
			return true
		}
	}
	return false
}

func readFile(path string, overlay map[string][]byte) ([]byte, error) {
	if b, ok := overlay[path]; ok {
		return b, nil
	}
	return os.ReadFile(path)
}
