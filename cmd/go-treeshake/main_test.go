package main

import (
	"flag"
	"strings"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	fs.String("o", "", "")
	fs.Bool("v", false, "")
	addSpecFlags(fs)
	ours, goArgs, err := splitArgs(fs, strings.Fields(`-o app -ldflags -s -trimpath -no-fmt -tags=prod -gcflags all=-N -v ./cmd/app`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ours, " "); got != "-o app -no-fmt -v" {
		t.Errorf("ours = %q", got)
	}
	if got := strings.Join(goArgs, " "); got != "-ldflags -s -trimpath -tags=prod -gcflags all=-N ./cmd/app" {
		t.Errorf("goArgs = %q", got)
	}
	if _, _, err := splitArgs(fs, []string{"-overlay", "x.json"}); err == nil {
		t.Error("-overlay must be rejected")
	}
	_, goArgs, _ = splitArgs(fs, []string{"-v", "--", "-o", "x", "."})
	if strings.Join(goArgs, " ") != "-o x ." {
		t.Errorf("after --: %q", goArgs)
	}
}

func TestSpecDefaults(t *testing.T) {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	sf := addSpecFlags(fs)
	fs.Parse([]string{"-no-reflect"})
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	s := sf.resolve(set, nil)
	if !s.template || s.reflect || !s.runtime || s.fips || !s.fmtAuto || s.fmtForce {
		t.Errorf("resolve = %+v", s)
	}
}
