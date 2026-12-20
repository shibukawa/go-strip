// rpcmiss hands the service to net/rpc through reflect.Value.Set, a flow the
// static type analysis does not model. It demonstrates the safety net:
// reflect-trace records the type and adds it to the plan.
package main

import (
	"fmt"
	"net"
	"net/rpc"
	"reflect"
)

type Hidden struct{}

func (*Hidden) Twice(n int, reply *int) error { *reply = 2 * n; return nil }

var service any

func main() {
	reflect.ValueOf(&service).Elem().Set(reflect.ValueOf(new(Hidden)))
	srv := rpc.NewServer()
	if err := srv.Register(service); err != nil {
		panic(err)
	}
	c1, c2 := net.Pipe()
	go srv.ServeConn(c1)
	client := rpc.NewClient(c2)
	var n int
	if err := client.Call("Hidden.Twice", 21, &n); err != nil {
		panic(err)
	}
	fmt.Println("Twice:", n)
}
