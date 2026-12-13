package portal

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sandtrap/platform/internal/platformstatus"
)

// mock serves a fixture report instead of calling the controller. The data is fake and
// every response says so with X-Sandtrap-Mock. The scenario is chosen per request with
// ?scenario=healthy|degraded|unhealthy|unreachable, honoured only in mock mode.
func (s *server) mock(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Sandtrap-Mock", "1")
	scenario := r.URL.Query().Get("scenario")
	if scenario == "unreachable" {
		writeError(w, http.StatusBadGateway, "upstream_unreachable", "controller unreachable")
		return
	}
	rep, ok := MockReport(scenario, s.cfg.Now())
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown_scenario", "scenario must be healthy, degraded, unhealthy or unreachable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rep)
}

// MockReport builds the fixture for a scenario; "" means healthy. The checks match the
// names and messages the real controller produces.
func MockReport(scenario string, now time.Time) (platformstatus.Report, bool) {
	check := func(name string, critical bool, status platformstatus.State, ms int64, msg string) platformstatus.Check {
		return platformstatus.Check{Name: name, Status: status, Critical: critical, LatencyMS: ms, Message: msg}
	}
	h := platformstatus.Healthy
	checks := []platformstatus.Check{
		check("postgres", true, h, 4, ""),
		check("kubernetes", true, h, 31, ""),
		check("migrations", true, h, 3, ""),
		check("backend.loki", false, h, 22, ""),
	}
	overall := platformstatus.Healthy
	switch scenario {
	case "", "healthy":
	case "degraded":
		checks[3] = check("backend.loki", false, platformstatus.Degraded, 5003, "endpoint returned HTTP 503")
		overall = platformstatus.Degraded
	case "unhealthy":
		checks[0] = check("postgres", true, platformstatus.Unhealthy, 5001, "connection refused")
		overall = platformstatus.Unhealthy
	default:
		return platformstatus.Report{}, false
	}
	return platformstatus.Report{Status: overall, CheckedAt: now.UTC().Truncate(time.Second), ControllerVersion: "mock", Checks: checks}, true
}
