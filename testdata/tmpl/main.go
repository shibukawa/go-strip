// tmpl renders text/template and html/template templates that call methods
// on the data, from constants, //go:embed strings and an embed.FS.
package main

import (
	"embed"
	htmltemplate "html/template"
	"os"
	"regexp"
	"strings"
	"text/template"
)

type User struct {
	First, Last string
	Tags        []string
}

func (u User) FullName() string             { return u.First + " " + u.Last }
func (u *User) Greeting(p string) string    { return p + ", " + u.First }
func (u User) Initials() (string, error)    { return u.First[:1] + u.Last[:1], nil }
func (u User) NeverUsedInTemplates() string { return strings.Repeat("x", 3) }

type Page struct {
	Title string
	User  *User
	Items map[string]int
}

func (p Page) Upper() string { return strings.ToUpper(p.Title) }

//go:embed tpl/inline.txt
var inline string

//go:embed tpl
var files embed.FS

const textTmpl = `{{define "row"}}[{{.}}]{{end}}Hi {{.User.FullName}} / {{.User.Greeting "hello"}} / {{.User.Initials}}
{{range $k, $v := .Items}}{{template "row" $k}}={{$v}} {{end}}
{{with $u := .User}}{{len $u.Tags}} tags: {{range $u.Tags}}{{.}},{{end}}{{end}}
`

func main() {
	page := Page{Title: "<Gophers & co>", User: &User{"Rob", "Pike", []string{"go", "plan9"}}, Items: map[string]int{"a": 1, "b": 2}}
	t := template.Must(template.New("text").Parse(textTmpl))
	if err := t.Execute(os.Stdout, page); err != nil {
		panic(err)
	}
	t2 := template.Must(template.New("inline").Delims("[[", "]]").Parse(inline))
	if err := t2.Execute(os.Stdout, page); err != nil {
		panic(err)
	}
	h := htmltemplate.Must(htmltemplate.ParseFS(files, "tpl/*.html"))
	if err := h.ExecuteTemplate(os.Stdout, "page.html", page); err != nil {
		panic(err)
	}
	// A method that no template mentions must still exist for direct calls.
	os.Stdout.WriteString(page.User.NeverUsedInTemplates() + "\n")
}

// Unused package state: the first one is opted out in source.
//
// go-treeshake:keep
var keptTable = strings.Repeat("abc", 10)

var droppedTable = strings.Repeat("def", 10)

var unusedRE = regexp.MustCompile(`a+b`)
