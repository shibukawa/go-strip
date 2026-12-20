package toolchain

import "testing"

func TestCheckVersions(t *testing.T) {
	for _, c := range []struct {
		built, tc string
		ok        bool
	}{
		{"go1.27.1", "go1.27.5", true},
		{"go1.28rc1", "go1.27.5", true},
		{"go1.27.5", "go1.28rc1", false},
		{"go1.27.5", "go1.28.0", false},
		{"devel go1.29-abc", "go1.28rc1", true},
	} {
		if err := checkVersions(c.built, c.tc); (err == nil) != c.ok {
			t.Errorf("checkVersions(%q, %q) = %v", c.built, c.tc, err)
		}
	}
}
