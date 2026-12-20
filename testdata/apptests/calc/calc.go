// Package calc has package state that the program does not use but the
// tests do.
package calc

import (
	"errors"
	"regexp"
	"strings"
)

// Arith is an RPC service.
type Arith int

// Mul multiplies.
func (*Arith) Mul(args [2]int, reply *int) error { *reply = args[0] * args[1]; return nil }

// ErrBad is returned by Check.
var ErrBad = errors.New("calc: bad name")

var nameRE = regexp.MustCompile(`^[a-z]+$`)

var replacer = strings.NewReplacer("a", "4", "e", "3")

// Double is the only function the program uses.
func Double(n int) int { return 2 * n }

// Check validates a name (only the tests call it).
func Check(s string) error {
	if !nameRE.MatchString(s) {
		return ErrBad
	}
	return nil
}

// Leet rewrites letters (only the tests call it).
func Leet(s string) string { return replacer.Replace(s) }
