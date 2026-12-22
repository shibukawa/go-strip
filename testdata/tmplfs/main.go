// Command tmplfs reads templates from an embed.FS with a pattern computed at
// run time (path.Join("templates", name)), like a scaffolding generator. The
// set of templates is still known at build time: it is a subset of the
// embedded files.
package main

import (
	"embed"
	"os"
	"path"
	"strings"
	"text/template"
)

//go:embed templates
var templates embed.FS

type platform struct {
	name     string
	template string
}

var platforms = []*platform{
	{name: "go", template: "Dockerfile.golang"},
	{name: "node", template: "Dockerfile.node"},
}

type project struct {
	Name    string
	Version string
}

func (p project) Image() string { return strings.ToLower(p.Name) + ":" + p.Version }

func main() {
	funcs := template.FuncMap{"upper": strings.ToUpper}
	data := project{Name: "Demo", Version: "1.2"}
	for _, pl := range platforms {
		for _, tmpl := range []string{pl.template, "compose.yaml"} {
			t, err := template.New(tmpl).Funcs(funcs).Option("missingkey=zero").
				ParseFS(templates, path.Join("templates", tmpl))
			if err != nil {
				panic(err)
			}
			if err := t.Execute(os.Stdout, data); err != nil {
				panic(err)
			}
		}
	}
}
