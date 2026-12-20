// tmpldyn parses a template that is only known at run time; the template
// specialization must refuse to apply.
package main

import (
	"os"
	"text/template"
)

type T struct{}

func (T) Secret() string { return "secret method" }

func main() {
	src := "{{.Secret}}\n"
	if len(os.Args) > 1 {
		src = os.Args[1]
	}
	template.Must(template.New("x").Parse(src)).Execute(os.Stdout, T{})
}
