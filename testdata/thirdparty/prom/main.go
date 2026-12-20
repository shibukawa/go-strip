package main

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "hits", Help: "h"})
	c.Add(3)
	fmt.Println("desc:", c.Desc().String())
}
