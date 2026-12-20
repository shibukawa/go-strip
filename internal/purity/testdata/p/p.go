package p

import (
	"errors"
	"flag"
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
