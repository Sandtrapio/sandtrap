package telemetry

import (
	"fmt"
	"strings"
)

var allowedSignals = map[string]bool{"logs": true, "traces": true, "metrics": true}

type QueryRequest struct {
	ActorID   string
	SandboxID string
	Signal    string
	Query     string
}

func NewQueryRequest(actorID, sandboxID, signal, query string) (QueryRequest, error) {
	if strings.TrimSpace(actorID) == "" || strings.TrimSpace(sandboxID) == "" {
		return QueryRequest{}, fmt.Errorf("actor and sandbox identifiers are required")
	}
	if !allowedSignals[signal] {
		return QueryRequest{}, fmt.Errorf("unsupported telemetry signal %q", signal)
	}
	if strings.TrimSpace(query) == "" {
		return QueryRequest{}, fmt.Errorf("telemetry query is required")
	}
	return QueryRequest{ActorID: actorID, SandboxID: sandboxID, Signal: signal, Query: query}, nil
}

// RequiredFilter is owned by the platform and must be conjoined with every backend query.
func (q QueryRequest) RequiredFilter() string {
	return fmt.Sprintf(`telemetry.origin="sandbox", sandbox.id="%s"`, q.SandboxID)
}
