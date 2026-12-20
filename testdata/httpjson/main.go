// httpjson starts an HTTP server on loopback, queries it with the client
// and round-trips JSON.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

type item struct {
	Name  string   `json:"name"`
	Tags  []string `json:"tags,omitempty"`
	Price float64  `json:"price"`
}

func main() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(item{Name: r.PathValue("name"), Tags: []string{"a", "b"}, Price: 1.5})
	})
	mux.HandleFunc("POST /echo", func(w http.ResponseWriter, r *http.Request) {
		var it item
		if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		it.Price *= 2
		json.NewEncoder(w).Encode(it)
	})
	go http.Serve(ln, mux)
	base := "http://" + ln.Addr().String()

	resp, err := http.Get(base + "/items/gopher")
	if err != nil {
		panic(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	fmt.Printf("GET %d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)

	resp, err = http.Post(base+"/echo", "application/json", strings.NewReader(`{"name":"x","price":2}`))
	if err != nil {
		panic(err)
	}
	var it item
	json.NewDecoder(resp.Body).Decode(&it)
	resp.Body.Close()
	fmt.Printf("POST %d %+v\n", resp.StatusCode, it)

	resp, _ = http.Post(base+"/echo", "application/json", strings.NewReader(`{bad`))
	body, _ = io.ReadAll(resp.Body)
	fmt.Printf("BAD %d %s", resp.StatusCode, body)
	resp, _ = http.Get(base + "/missing")
	fmt.Println("MISSING", resp.Status)
}
