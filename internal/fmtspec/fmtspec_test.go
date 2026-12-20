package fmtspec

import "testing"

func TestParseFormat(t *testing.T) {
	for f, ok := range map[string]bool{
		"plain":          true,
		"%d %s %v %t %q": true,
		"100%%":          true,
		"%5d":            false,
		"%-s":            false,
		"%x":             false,
		"%[1]d":          false,
		"trailing %":     false,
	} {
		if _, got := parseFormat(f); got != ok {
			t.Errorf("parseFormat(%q) ok = %v, want %v", f, got, ok)
		}
	}
	vs, _ := parseFormat("a%db%%c%s")
	if len(vs) != 3 || vs[0].lit != "a" || vs[0].v != 'd' || vs[1].lit != "b%c" || vs[1].v != 's' || vs[1].argi != 1 || vs[2].lit != "" {
		t.Fatalf("parseFormat = %+v", vs)
	}
}
