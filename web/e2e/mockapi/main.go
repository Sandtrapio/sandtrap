// Command mockapi serves the status fixtures at GET /api/status, the path the
// SB-56 portal will expose. It stands in for the portal in the web e2e suite
// (web/e2e/run.sh), so the page is tested against the same data contract.
//
// The scenario is chosen at runtime so one Playwright run can walk all states:
//
//	PUT /__scenario/{name}
//
// Fixture scenarios answer 200 with the fixture. The mock-only scenarios are:
//
//	unreachable  502 {"error":"controller unreachable"}, the portal's answer when it cannot reach the controller
//	invalid      200 with a body that is not JSON
//	hang         waits 20 s before answering, so the page's request timeout fires
package main

import (
	"embed"
	"flag"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed fixtures/*.json
var fixtures embed.FS

const hangFor = 20 * time.Second

var mockOnly = map[string]bool{"unreachable": true, "invalid": true, "hang": true}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "listen address")
	flag.Parse()

	var mu sync.RWMutex
	scenario := "healthy"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		s := scenario
		mu.RUnlock()
		w.Header().Set("Cache-Control", "no-store")
		switch s {
		case "unreachable":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"controller unreachable"}` + "\n"))
			return
		case "invalid":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("not json\n"))
			return
		case "hang":
			select {
			case <-time.After(hangFor):
			case <-r.Context().Done():
				return
			}
			s = "healthy"
		}
		body, err := fixtures.ReadFile("fixtures/" + s + ".json")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	mux.HandleFunc("PUT /__scenario/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if _, err := fixtures.ReadFile("fixtures/" + name + ".json"); err != nil && !mockOnly[name] {
			http.Error(w, "unknown scenario", http.StatusNotFound)
			return
		}
		mu.Lock()
		scenario = name
		mu.Unlock()
		_, _ = w.Write([]byte(strings.ToUpper(name) + "\n"))
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	log.Printf("mockapi listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}
