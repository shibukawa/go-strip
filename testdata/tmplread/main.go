// Command tmplread reads template text from an embed.FS with ReadFile and
// parses it, once with a constant file name and once with a name chosen at
// run time.
package main

import (
	"embed"
	"io/fs"
	"os"
	"strings"
	"text/template"
)

//go:embed templates
var templates embed.FS

type page struct{ Title string }

func (p page) Upper() string { return strings.ToUpper(p.Title) }

func render(name string) {
	b, err := fs.ReadFile(templates, "templates/"+name)
	if err != nil {
		panic(err)
	}
	t := template.Must(template.New(name).Parse(string(b)))
	if err := t.Execute(os.Stdout, page{Title: "hello"}); err != nil {
		panic(err)
	}
}

func main() {
	head, err := templates.ReadFile("templates/head.txt")
	if err != nil {
		panic(err)
	}
	t := template.Must(template.New("head").Parse(string(head)))
	t.Execute(os.Stdout, page{Title: "head"})
	for _, n := range []string{"a.txt", "b.txt"} {
		render(n)
	}
}
