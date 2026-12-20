package main

import (
	"fmt"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func main() {
	t := language.Make("ja-JP")
	fmt.Println(t, cases.Title(language.English).String("hello world"))
}
