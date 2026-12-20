// rpcdemo registers a net/rpc service (net/rpc enumerates the receiver's
// methods with reflect.Type.Method(i), which normally makes the linker keep
// every exported method of every type) and calls it over an in-memory pipe.
package main

import (
	"errors"
	"fmt"
	"net"
	"net/rpc"
	"strings"
)

type Args struct{ A, B int }

type Arith int

func (*Arith) Mul(args Args, reply *int) error { *reply = args.A * args.B; return nil }

func (*Arith) Div(args Args, reply *int) error {
	if args.B == 0 {
		return errors.New("divide by zero")
	}
	*reply = args.A / args.B
	return nil
}

type Echo struct{ prefix string }

func (e *Echo) Say(s string, reply *string) error { *reply = e.prefix + strings.ToUpper(s); return nil }

// Report has exported methods but is never registered nor called through
// reflection; it is only used through an interface.
type Report struct{ lines []string }

func (r *Report) String() string { return strings.Join(r.lines, "\n") }

func (r *Report) Markdown() string {
	var b strings.Builder
	for i, l := range r.lines {
		fmt.Fprintf(&b, "%d. **%s**\n", i+1, strings.Title(l))
	}
	return b.String()
}

func main() {
	srv := rpc.NewServer()
	if err := srv.Register(new(Arith)); err != nil {
		panic(err)
	}
	if err := srv.RegisterName("Echo", &Echo{prefix: "> "}); err != nil {
		panic(err)
	}
	c1, c2 := net.Pipe()
	go srv.ServeConn(c1)
	client := rpc.NewClient(c2)
	defer client.Close()

	var n int
	if err := client.Call("Arith.Mul", Args{6, 7}, &n); err != nil {
		panic(err)
	}
	fmt.Println("Mul:", n)
	err := client.Call("Arith.Div", Args{1, 0}, &n)
	fmt.Println("Div error:", err)
	var s string
	client.Call("Echo.Say", "hello", &s)
	fmt.Println("Say:", s)
	err = client.Call("Arith.Nope", Args{}, &n)
	fmt.Println("missing:", err)

	var st fmt.Stringer = &Report{lines: []string{"a", "b"}}
	fmt.Println(st)
}
