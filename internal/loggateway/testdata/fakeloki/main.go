// Command fakeloki records every request it receives on :80 and serves the
// record on :8081. It stands in for Loki's OTLP push endpoint in the gateway
// test. It runs inside a container, as the entrypoint.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync"
)

type record struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   []byte `json:"body"`
}

func main() {
	var (
		mu   sync.Mutex
		seen = []record{}
	)
	push := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if raw, err = io.ReadAll(zr); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		mu.Lock()
		seen = append(seen, record{Method: r.Method, Path: r.URL.RequestURI(), Body: raw})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	})
	ctl := http.NewServeMux()
	ctl.HandleFunc("/recorded", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(seen); err != nil {
			log.Print(err)
		}
	})
	go func() { log.Fatal(http.ListenAndServe(":8081", ctl)) }()
	log.Fatal(http.ListenAndServe(":80", push))
}
