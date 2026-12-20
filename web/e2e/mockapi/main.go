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
//	emptyobject  200 {}, JSON but not a status report
//	errorbody    200 {"error":"controller unreachable"}, an error body sent with 200
//	badchecks    200 with "checks" as an object, not an array
//	drop         closes the connection without a response
//	huge         200 with a 100,000-character message, a 300-character name and 700 failing checks
//	hang         waits 20 s before answering, so the page's request timeout fires
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed fixtures/*.json
var fixtures embed.FS

const hangFor = 20 * time.Second

// raw bodies answered with 200 for the malformed-report scenarios.
var raw = map[string]string{
	"emptyobject": `{}`,
	"errorbody":   `{"error":"controller unreachable"}`,
	"badchecks":   `{"status":"healthy","checked_at":"2026-12-07T04:30:00Z","controller_version":"v0.14.2","checks":{}}`,
}

var mockOnly = map[string]bool{
	"unreachable": true, "invalid": true, "hang": true, "drop": true, "huge": true,
	"emptyobject": true, "errorbody": true, "badchecks": true,
}

// hugeReport is the large-input scenario: long text in one check, a long name in another,
// and enough failing checks that the summary has to cap its list of names.
func hugeReport() ([]byte, error) {
	type check struct {
		Name      string `json:"name"`
		Status    string `json:"status"`
		Critical  bool   `json:"critical"`
		LatencyMS int    `json:"latency_ms"`
		Message   string `json:"message"`
	}
	type report struct {
		Status            string  `json:"status"`
		CheckedAt         string  `json:"checked_at"`
		ControllerVersion string  `json:"controller_version"`
		Checks            []check `json:"checks"`
	}
	r := report{
		Status:            "degraded",
		CheckedAt:         "2026-12-07T04:30:00Z",
		ControllerVersion: "v0.14.2",
		Checks: []check{
			{Name: "backend.long-message", Status: "degraded", LatencyMS: 5, Message: strings.Repeat("m", 100000)},
			{Name: "backend." + strings.Repeat("n", 292), Status: "degraded", LatencyMS: 5, Message: "long name"},
		},
	}
	for i := 0; i < 700; i++ {
		r.Checks = append(r.Checks, check{
			Name:      fmt.Sprintf("backend.check-%03d", i),
			Status:    "degraded",
			LatencyMS: 5,
			Message:   "endpoint returned HTTP 503",
		})
	}
	return json.Marshal(r)
}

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
		if body, ok := raw[s]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body + "\n"))
			return
		}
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
		case "drop":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack not supported", http.StatusInternalServerError)
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				return
			}
			_ = conn.Close()
			return
		case "huge":
			body, err := hugeReport()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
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
