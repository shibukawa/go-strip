package p

import (
	"errors"
	"flag"
	"fmt"
	"iter"
	"os"
	"strings"
	"sync"
)

var registry = map[string]int{}

type T struct{ a []int }

func newT(n int) *T {
	t := &T{}
	for i := 0; i < n; i++ {
		t.a = append(t.a, i)
	}
	return t
}

func (t *T) set(i int) { t.a[i] = 1 }

func pureCtor() *T         { t := newT(3); t.set(0); return t }
func writesGlobal()        { registry["x"] = 1 }
func callsRegister()       { register("y") }
func register(name string) { registry[name] = 2 }
func errNew() error        { return errors.New("x") }
func replacer() any        { return strings.NewReplacer("a", "b") }
func usesFlag() *string    { return flag.String("name", "", "") }
func writesFile()          { os.Stdout.Write([]byte("x")) }
func viaParam(t *T)        { t.set(1) }
func freshViaParam()       { viaParam(newT(2)) }
func globalViaParam()      { viaParam(globalT) }

var globalT = newT(2)

var once sync.Once
var cached *T

func lazy() { once.Do(func() { cached = newT(1) }) }

// --- function values resolved at the call site ---

type option func(*config)

type config struct{ n int }

func withN(n int) option { return func(c *config) { c.n = n } }

func newConfig(opts ...option) *config {
	c := &config{}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Functional options writing only the fresh config: pure.
func optionsPure() *config { return newConfig(withN(1)) }

func setRegistry(c *config) { registry["x"] = 1 }

// An option writing package state is a write.
func optionsWrite() *config { return newConfig(setRegistry) }

// A field function value: the only store is of a pure function.
type lazyVal struct{ get func() int }

func one() int { return 1 }

func fieldCall() int {
	l := &lazyVal{get: one}
	return l.get()
}

// Iterator factory: seq(xs)(yield).
func seq(xs []int) func(func(int) bool) {
	return func(yield func(int) bool) {
		for _, x := range xs {
			if !yield(x) {
				return
			}
		}
	}
}

func iterSum() int {
	s := 0
	for x := range seq([]int{1, 2}) {
		s += x
	}
	return s
}

// A goroutine and a local channel: effects are those of the goroutine.
func goroutineLocal() int {
	ch := make(chan int)
	go func() { ch <- 1; close(ch) }()
	s := 0
	for v := range ch {
		s += v
	}
	return s
}

var events = make(chan int, 1)

// Sending on a package channel changes package state.
func sendGlobal() { events <- 1 }

// A float taken from (float64, error) carries no pointers.
type acc struct{ q float64 }

func parseQ() []acc {
	a := []acc{{}}
	a[0].q, _ = parseFloat("1")
	return a
}

var errSyntax = errorString("syntax")

type errorString string

func (e errorString) Error() string { return string(e) }

func parseFloat(s string) (float64, error) {
	if s == "" {
		return 0, errSyntax
	}
	return 1, nil
}

// cwd only reads the file system.
func cwd() string { d, _ := os.Getwd(); return d }

// enabled stands for a mode flag such as crypto/internal/fips140.Enabled.
var enabled bool

func gated() {
	if !enabled {
		return
	}
	os.Stdout.Write([]byte("self-test passed"))
}

func gatedPositive() {
	if enabled {
		os.Stdout.Write([]byte("self-test passed"))
	}
	registry["z"] = 3
}

// Writes through a parameter that stay in the object it points to do not
// write what that object points to.
type node struct {
	next *node
	v    int
}

type holder struct{ p *node }

var gNode = &node{}

func setV(n *node)                     { n.v = 1 }
func setNextV(n *node)                 { n.next.v = 1 }
func setViaValue(h holder)             { h.p.v = 1 }
func setViaPtrPtr(pp **node)           { (*pp).v = 1 }
func setViaSlice(ns []*node)           { ns[0].v = 1 }
func setViaIface(x interface{ set() }) { x.set() }
func (n *node) set()                   { n.v = 2 }
func shallowCaller()                   { n := &node{next: gNode}; setV(n) }
func deepCaller()                      { n := &node{next: gNode}; setNextV(n) }
func valueCaller()                     { setViaValue(holder{p: gNode}) }
func ptrPtrCaller()                    { x := gNode; setViaPtrPtr(&x) }
func sliceCaller()                     { setViaSlice([]*node{gNode}) }
func ifaceCaller()                     { setViaIface(gNode) }
func shallowTwiceCaller()              { n := &node{next: gNode}; setVTwice(n) }
func setVTwice(n *node)                { setV(n); setV(n) }
func deepTwiceCaller()                 { setVOf(&node{next: gNode}) }
func setVOf(n *node)                   { setV(n.next) }

// A state machine (text/template/parse's lexer): the states are the
// functions reachable through the values the states return.
type lx struct{ n int }

type stateFn func(*lx) stateFn

func stA(l *lx) stateFn {
	l.n++
	if l.n > 3 {
		return nil
	}
	return stB
}
func stB(l *lx) stateFn     { return l.next() }
func (l *lx) next() stateFn { return stA }
func stD(l *lx) stateFn     { return stE }
func stE(l *lx) stateFn     { registry["state"] = 1; return nil }

func runStates() int {
	l := &lx{}
	state := stA
	for state != nil {
		state = state(l)
	}
	return l.n
}

func runStatesWrite() {
	l := &lx{}
	state := stD
	for state != nil {
		state = state(l)
	}
}

// Factories returning the result of another factory (strings.SplitSeq).
func seq1(s string, k int) iter.Seq[string] {
	return func(yield func(string) bool) { yield(s[k:]) }
}
func seq2(s string) iter.Seq[string] { return seq1(s, 1) }
func seqW1(s string) iter.Seq[string] {
	return func(yield func(string) bool) { registry[s] = 4; yield(s) }
}
func seqW2(s string) iter.Seq[string] { return seqW1(s) }

func useSeq2() int {
	n := 0
	for x := range seq2("abc") {
		n += len(x)
	}
	return n
}

func useSeqW2() {
	for range seqW2("abc") {
	}
}

func scanInt() int { var n int; fmt.Sscan("12", &n); return n }

func forwardArgs(args ...any) string { return fmt.Sprintf("%v %v", args...) }

// Results of a function with several results are kept apart: of
// (*node, error), only the error may be errBad.
var errBad = errors.New("bad")

type tree struct{ fields []string }

func mkTree(s string) (*tree, error) {
	if s == "" {
		return nil, errBad
	}
	return &tree{}, nil
}

// wrapTree stores its argument into an object it creates (text/template's
// newChain): the result does not point to what the argument does.
type chainT struct {
	t *tree
	f []string
}

func wrapTree(t *tree) *chainT { return &chainT{t: t} }

func (c *chainT) add(s string) { c.f = append(c.f, s) }

func tupleParts() {
	t, _ := mkTree("x")
	if t != nil {
		t.fields = append(t.fields, "a")
	}
}

func tupleChain() {
	t, _ := mkTree("x")
	c := wrapTree(t)
	c.add("a")
}

// The negative cases: a component that is the global, or a result that
// points into its argument.
func getGNode() (*node, error) { return gNode, nil }

func tupleGlobal() {
	n, _ := getGNode()
	n.v = 1
}

func passNode(n *node) *node { return n }

func retParamWrite() { passNode(gNode).v = 2 }
