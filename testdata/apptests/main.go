// apptests is a small program with tests, used to exercise `go-treeshake test`.
package main

import (
	"fmt"
	"net/rpc"

	"example.com/testdata/apptests/calc"
)

func main() {
	srv := rpc.NewServer()
	if err := srv.Register(new(calc.Arith)); err != nil {
		panic(err)
	}
	fmt.Println("double:", calc.Double(21))
}
