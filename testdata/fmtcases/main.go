// fmtcases prints many values through fmt so that the fmt specialization can
// be compared byte-for-byte against the real fmt package.
package main

import (
	"errors"
	"fmt"
	"math"
	"os"
)

type myInt int
type myStr string
type stringer int

func (s stringer) String() string { return "S" }

func main() {
	floats := []float64{0, -0.0, 1, -1, 0.1, 1.0 / 3, 1e6, 1e20, 1e21, 1e-4, 1e-5, 123456789, 1.5e300, math.SmallestNonzeroFloat64, math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN()}
	for _, f := range floats {
		fmt.Println(f, float32(f))
		fmt.Printf("%v|%v\n", f, float32(f))
	}
	ints := []int64{0, 1, -1, math.MaxInt64, math.MinInt64, 42}
	for _, i := range ints {
		fmt.Println(i, int8(i), uint64(i), uint8(i), myInt(i))
		fmt.Printf("%d %v %d\n", i, uint32(i), myInt(i))
	}
	for _, s := range []string{"", "a b", "tab\t", "ü☺", "\x00\xff", `"q"`} {
		fmt.Println(s, myStr(s), len(s))
		fmt.Printf("[%s] %q %v\n", s, s, myStr(s))
		fmt.Print(s, 1, 2, s, true, "\n")
	}
	fmt.Print(1, 2, "x", 3, "\n")
	fmt.Println(true, false, 'x', "100%")
	fmt.Printf("100%% %t %v\n", true, false)
	fmt.Fprintln(os.Stderr, "to stderr", 7)
	fmt.Fprintf(os.Stdout, "fprintf %d\n", 8)
	s := fmt.Sprintf("%s=%d", "k", 9) + fmt.Sprint("a", 1, 2) + fmt.Sprintln("z")
	fmt.Print(s)
	err := fmt.Errorf("wrapped %q", "x")
	fmt.Println(err.Error(), errors.Unwrap(err) == nil)
	// Not specializable: kept as fmt calls.
	fmt.Println(stringer(1), []int{1, 2}, map[string]int{"a": 1}, err)
	fmt.Printf("%5d|%-4s|%x\n", 3, "ab", 255)
}
