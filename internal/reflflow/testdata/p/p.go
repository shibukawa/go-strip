package main

import (
	"fmt"
	"reflect"
)

type A int

func (A) M() {}

type B int

func (B) N() {}

type C struct{}

func (*C) P() {}

type holder struct{ t reflect.Type }

// lookup enumerates the methods of whatever it is given (like net/rpc).
func lookup(x any) []string {
	h := &holder{t: reflect.TypeOf(x)}
	var out []string
	for i := 0; i < h.t.NumMethod(); i++ {
		out = append(out, h.t.Method(i).Name)
	}
	return out
}

func viaPointer(x any) []string { return lookup2(reflect.PointerTo(reflect.TypeOf(x))) }

func lookup2(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumMethod(); i++ {
		out = append(out, t.Method(i).Name)
	}
	return out
}

func main() {
	fmt.Println(lookup(A(0)))
	fmt.Println(viaPointer(C{}))
	var unrelated any = B(0)
	fmt.Println(unrelated)
}
