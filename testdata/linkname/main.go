// Command linkname checks that an initializer of a variable pushed to another
// package with //go:linkname is kept (purego's fakecgo does this for runtime
// and syscall).
package main

import (
	"example.com/testdata/linkname/hook"
	_ "example.com/testdata/linkname/provider"
)

func main() {
	println("provided:", hook.Get())
}
