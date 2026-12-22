// Package provider pushes a value into package hook with //go:linkname.
// Nothing in Go code reads provided here: only the linker connects it.
package provider

import _ "unsafe" // for go:linkname

//go:linkname provided example.com/testdata/linkname/hook.provided
var provided = newValue() // computed at init time

func newValue() *int {
	v := 42
	return &v
}
