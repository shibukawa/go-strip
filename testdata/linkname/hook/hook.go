// Package hook reads a variable that another package provides with a push
// //go:linkname, the way runtime and syscall receive purego's fakecgo hooks.
package hook

import _ "unsafe" // for go:linkname

//go:linkname provided
var provided *int

// Get returns the provided value, or -1 if no package provided one.
func Get() int {
	if provided == nil {
		return -1
	}
	return *provided
}
