package platformstatus

import (
	"fmt"
	"net/http"
	"strings"
)

type Handler struct{ Checker *Checker }

func (h Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		report := h.Checker.Check(r.Context())
		code := http.StatusOK
		if report.Status == Unhealthy {
			code = http.StatusServiceUnavailable
		}
		WriteJSON(w, code, report)
	})
	mux.HandleFunc("/api/v1/platform/status", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, h.Checker.Check(r.Context()))
	})
	mux.HandleFunc("/metrics", h.metrics)
}

func (h Handler) metrics(w http.ResponseWriter, r *http.Request) {
	report := h.Checker.Check(r.Context())
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	ready := 1
	if report.Status == Unhealthy {
		ready = 0
	}
	_, _ = fmt.Fprintf(w, "# HELP sandtrap_platform_ready Whether critical platform dependencies are healthy.\n# TYPE sandtrap_platform_ready gauge\nsandtrap_platform_ready %d\n", ready)
	_, _ = fmt.Fprintln(w, "# HELP sandtrap_platform_check_status Platform check state (1 for current state).\n# TYPE sandtrap_platform_check_status gauge")
	_, _ = fmt.Fprintln(w, "# HELP sandtrap_platform_check_duration_seconds Duration of the latest platform check.\n# TYPE sandtrap_platform_check_duration_seconds gauge")
	for _, check := range report.Checks {
		name := strings.NewReplacer("\\", "_", "\"", "_", "\n", "_").Replace(check.Name)
		for _, state := range []State{Healthy, Degraded, Unhealthy} {
			value := 0
			if check.Status == state {
				value = 1
			}
			_, _ = fmt.Fprintf(w, "sandtrap_platform_check_status{component=\"%s\",status=\"%s\"} %d\n", name, state, value)
		}
		_, _ = fmt.Fprintf(w, "sandtrap_platform_check_duration_seconds{component=\"%s\"} %.3f\n", name, float64(check.LatencyMS)/1000)
	}
}
