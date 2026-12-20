// cli exercises flag, regexp, text/template, time, sort, strconv, os, errors.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"
)

var (
	name  = flag.String("name", "world", "who to greet")
	count = flag.Int("n", 2, "repeat count")
)

var tmpl = template.Must(template.New("t").Funcs(template.FuncMap{"up": strings.ToUpper}).Parse(
	`{{range $i, $e := .Items}}{{$i}}:{{up $e}} {{end}}{{if .OK}}ok{{else}}ng{{end}}`))

func main() {
	flag.Parse()
	for i := 0; i < *count; i++ {
		fmt.Printf("hello %s #%d\n", *name, i)
	}
	re := regexp.MustCompile(`(\w+)@(\w+)\.com`)
	fmt.Println(re.FindAllStringSubmatch("a@b.com, c@d.com", -1))
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, map[string]any{"Items": []string{"x", "y"}, "OK": true}); err != nil {
		panic(err)
	}
	fmt.Println(buf.String())
	t := time.Date(2024, 2, 29, 13, 4, 5, 0, time.UTC)
	fmt.Println(t.Format(time.RFC1123), t.Add(36*time.Hour).Weekday(), t.YearDay())
	d, _ := time.ParseDuration("1h15m30.5s")
	fmt.Println(d, d.Seconds())
	xs := []string{"pear", "Apple", "fig", "banana"}
	slices.SortFunc(xs, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	fmt.Println(xs, strconv.Quote("tab\tü☺\x00"), strconv.FormatFloat(1.0/3, 'g', -1, 64))
	_, err := os.Open("/definitely/not/here")
	fmt.Println(errors.Is(err, fs.ErrNotExist), errors.Is(err, os.ErrNotExist), err)
	fmt.Println(unicode.IsUpper('Ä'), unicode.ToLower('Σ'), strings.EqualFold("Straße", "STRASSE"), strings.ToTitle("ǆ"))
	fmt.Println(filepath.Join("a", "..", "b", "c.txt"), filepath.Ext("x.tar.gz"))
	fmt.Printf("%v %q %x %8.3f %U %T\n", []int{1, 2}, "q", "hi", 3.14159, '⌘', err)
}
