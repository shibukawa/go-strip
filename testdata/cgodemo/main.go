// Command cgodemo uses cgo, which makes the go command link externally (the
// host linker resolves the relocations), and has functions that fold.
package main

/*
static int twice(int x) { return 2 * x; }
*/
import "C"

import (
	"fmt"
	"sort"
	"sync"
)

type celsius struct{ v int }
type kelvin struct{ v int }

func (c celsius) Value() int { return c.v * 3 }
func (k kelvin) Value() int  { return k.v * 3 }

type valuer interface{ Value() int }

var mu sync.Mutex
var seen []string

func noteA(s string) {
	mu.Lock()
	defer mu.Unlock()
	seen = append(seen, s)
}

func noteB(s string) {
	mu.Lock()
	defer mu.Unlock()
	seen = append(seen, s+"!")
}

func main() {
	fmt.Println("twice:", int(C.twice(21)))
	for _, v := range []valuer{celsius{1}, kelvin{2}} {
		fmt.Println(v.Value())
	}
	noteA("a")
	noteB("b")
	sort.Strings(seen)
	fmt.Println(seen)
}
