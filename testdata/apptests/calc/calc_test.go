package calc

import (
	"errors"
	"net"
	"net/rpc"
	"testing"
)

func TestDouble(t *testing.T) {
	if Double(4) != 8 {
		t.Fatal("Double")
	}
}

func TestCheck(t *testing.T) {
	if Check("abc") != nil || !errors.Is(Check("A1"), ErrBad) {
		t.Fatal("Check")
	}
}

func TestLeet(t *testing.T) {
	if got := Leet("beaker"); got != "b34k3r" {
		t.Fatalf("Leet = %q", got)
	}
}

// Echo is registered only by the tests: the program's reflection allowlist
// does not know it, the run-time trace finds it.
type Echo struct{}

func (Echo) Say(s string, reply *string) error { *reply = "echo " + s; return nil }

func TestRPC(t *testing.T) {
	srv := rpc.NewServer()
	if err := srv.Register(new(Arith)); err != nil {
		t.Fatal(err)
	}
	if err := srv.Register(Echo{}); err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	go srv.ServeConn(c1)
	cl := rpc.NewClient(c2)
	defer cl.Close()
	var n int
	if err := cl.Call("Arith.Mul", [2]int{6, 7}, &n); err != nil || n != 42 {
		t.Fatalf("Mul = %d, %v", n, err)
	}
	var s string
	if err := cl.Call("Echo.Say", "hi", &s); err != nil || s != "echo hi" {
		t.Fatalf("Say = %q, %v", s, err)
	}
}
