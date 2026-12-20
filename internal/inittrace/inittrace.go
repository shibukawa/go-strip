// Package inittrace runs a Go program with GODEBUG=inittrace=1 and
// summarizes the per-package initialization cost reported by the runtime.
package inittrace

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
)

// Entry is one "init <pkg> @... ms, X ms clock, Y bytes, Z allocs" line.
type Entry struct {
	Pkg    string
	Clock  float64 // ms
	Bytes  int64
	Allocs int64
}

var lineRE = regexp.MustCompile(`^init (\S+) @[0-9.]+ ms, ([0-9.]+) ms clock, ([0-9]+) bytes, ([0-9]+) allocs`)

// Parse extracts entries from stderr output.
func Parse(r io.Reader) ([]Entry, error) {
	var out []Entry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		m := lineRE.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		c, _ := strconv.ParseFloat(m[2], 64)
		b, _ := strconv.ParseInt(m[3], 10, 64)
		a, _ := strconv.ParseInt(m[4], 10, 64)
		out = append(out, Entry{m[1], c, b, a})
	}
	return out, sc.Err()
}

// Collect runs the binary and returns the entries.
func Collect(bin string, args []string) ([]Entry, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard
	_ = cmd.Run() // the program's own exit status is irrelevant
	return Parse(&stderr)
}

// Run prints a summary sorted by allocated bytes.
func Run(w io.Writer, bin string, args []string) error {
	es, err := Collect(bin, args)
	if err != nil {
		return err
	}
	if len(es) == 0 {
		return fmt.Errorf("no inittrace output (is %s a Go program?)", bin)
	}
	sort.Slice(es, func(i, j int) bool { return es[i].Bytes > es[j].Bytes })
	var tc float64
	var tb, ta int64
	fmt.Fprintf(w, "%-50s %10s %10s %8s\n", "package", "clock(ms)", "bytes", "allocs")
	for _, e := range es {
		tc += e.Clock
		tb += e.Bytes
		ta += e.Allocs
		fmt.Fprintf(w, "%-50s %10.3f %10d %8d\n", e.Pkg, e.Clock, e.Bytes, e.Allocs)
	}
	fmt.Fprintf(w, "%-50s %10.3f %10d %8d\n", "TOTAL", tc, tb, ta)
	return nil
}
