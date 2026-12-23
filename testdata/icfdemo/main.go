// Command icfdemo exercises what identical code folding changes: identical
// methods called through interfaces and method tables, generic functions
// instantiated for types of the same shape, deferred calls (each defer gets
// a wrapper), and garbage collection and panics while folded functions are
// on the stack. Its output must not depend on folding.
package main

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type shape interface {
	Area() int
	Name() string
}

// Identical bodies: Area of square and of tile fold together.
type square struct{ side int }
type tile struct{ side int }
type rect struct{ w, h int }

func (s square) Area() int    { return s.side * s.side }
func (t tile) Area() int      { return t.side * t.side }
func (r rect) Area() int      { return r.w * r.h }
func (s square) Name() string { return "square" }
func (t tile) Name() string   { return "tile" }
func (r rect) Name() string   { return "rect" }

type node struct {
	next *node
	val  []byte
}

// Identical code with pointers on the stack: GC must still find them.
func buildA(n int) *node {
	var head *node
	for i := 0; i < n; i++ {
		head = &node{next: head, val: make([]byte, 64)}
		if i%100 == 0 {
			runtime.GC()
		}
	}
	return head
}

func buildB(n int) *node {
	var head *node
	for i := 0; i < n; i++ {
		head = &node{next: head, val: make([]byte, 64)}
		if i%100 == 0 {
			runtime.GC()
		}
	}
	return head
}

func length(n *node) int {
	c := 0
	for ; n != nil; n = n.next {
		c += len(n.val)
	}
	return c
}

func sum[T ~int | ~int64](xs []T) T {
	var s T
	for _, x := range xs {
		s += x
	}
	return s
}

type meters int64
type seconds int64

var mu sync.Mutex
var log []string

func record(s string) {
	mu.Lock()
	defer mu.Unlock()
	log = append(log, s)
}

func record2(s string) {
	mu.Lock()
	defer mu.Unlock()
	log = append(log, strings.ToUpper(s))
}

func mayPanic(i int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("recovered: %v", r)
		}
	}()
	if i%3 == 0 {
		var m map[string]int
		m["x"] = i // panics
	}
	return nil
}

func main() {
	shapes := []shape{square{3}, tile{4}, rect{2, 5}}
	for _, s := range shapes {
		fmt.Println(s.Name(), s.Area())
	}
	// Through method tables (reflection).
	for _, s := range shapes {
		v := reflect.ValueOf(s).MethodByName("Area")
		fmt.Println("reflect", s.Name(), v.Call(nil)[0].Int())
	}
	fmt.Println(length(buildA(500)), length(buildB(700)))
	fmt.Println(sum([]meters{1, 2, 3}), sum([]seconds{4, 5}), sum([]int{6}))

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record(fmt.Sprint("a", i))
			record2(fmt.Sprint("b", i))
			runtime.GC()
		}()
	}
	wg.Wait()
	sort.Strings(log)
	fmt.Println(len(log), log[0], log[len(log)-1])

	n := 0
	for i := 0; i < 10; i++ {
		if err := mayPanic(i); err != nil {
			n++
			if i == 0 {
				fmt.Println(err)
			}
		}
	}
	fmt.Println("recovered", n)
	if err := errors.Join(errors.New("x"), errors.New("y")); err != nil {
		fmt.Println(strings.ReplaceAll(err.Error(), "\n", ","))
	}
	os.Stdout.Sync()
}
