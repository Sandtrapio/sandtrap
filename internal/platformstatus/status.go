package platformstatus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const RequiredMigration = "0001_platform_metadata"

type State string

const (
	Healthy   State = "healthy"
	Degraded  State = "degraded"
	Unhealthy State = "unhealthy"
)

type Check struct {
	Name      string `json:"name"`
	Status    State  `json:"status"`
	Critical  bool   `json:"critical"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message"`
}

type Report struct {
	Status            State     `json:"status"`
	CheckedAt         time.Time `json:"checked_at"`
	ControllerVersion string    `json:"controller_version"`
	Checks            []Check   `json:"checks"`
}

type Probe struct {
	Name     string
	Critical bool
	Run      func(context.Context) error
}

type Checker struct {
	Version         string
	Probes          []Probe
	PerCheckTimeout time.Duration
	OverallTimeout  time.Duration
	Now             func() time.Time

	mu   sync.RWMutex
	last Report
}

func (c *Checker) Check(ctx context.Context) Report {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.PerCheckTimeout <= 0 {
		c.PerCheckTimeout = 2 * time.Second
	}
	if c.OverallTimeout <= 0 {
		c.OverallTimeout = 8 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, c.OverallTimeout)
	defer cancel()
	report := Report{Status: Healthy, CheckedAt: c.Now().UTC(), ControllerVersion: c.Version}
	for _, probe := range c.Probes {
		started := time.Now()
		probeCtx, probeCancel := context.WithTimeout(ctx, c.PerCheckTimeout)
		err := probe.Run(probeCtx)
		probeCancel()
		check := Check{Name: probe.Name, Status: Healthy, Critical: probe.Critical, LatencyMS: time.Since(started).Milliseconds(), Message: "ok"}
		if err != nil {
			check.Status = Degraded
			if probe.Critical {
				check.Status = Unhealthy
			}
			check.Message = Sanitize(err.Error())
		}
		report.Checks = append(report.Checks, check)
	}
	sort.SliceStable(report.Checks, func(i, j int) bool { return report.Checks[i].Name < report.Checks[j].Name })
	for _, check := range report.Checks {
		if check.Status == Unhealthy {
			report.Status = Unhealthy
			break
		}
		if check.Status == Degraded {
			report.Status = Degraded
		}
	}
	c.mu.Lock()
	c.last = report
	c.mu.Unlock()
	return report
}

func (c *Checker) Last() Report { c.mu.RLock(); defer c.mu.RUnlock(); return c.last }

func Sanitize(message string) string {
	message = strings.ReplaceAll(message, "\n", " ")
	message = regexp.MustCompile(`(?i)(postgres(?:ql)?://)[^/@\s]+@`).ReplaceAllString(message, `${1}redacted@`)
	if len(message) > 240 {
		message = message[:240]
	}
	return message
}

func PostgresProbes(databaseURL string) []Probe {
	connect := func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, databaseURL) }
	return []Probe{
		{Name: "postgres.connection", Critical: true, Run: func(ctx context.Context) error {
			conn, err := connect(ctx)
			if err != nil {
				return fmt.Errorf("database connection failed")
			}
			defer func() { _ = conn.Close(ctx) }()
			return conn.Ping(ctx)
		}},
		{Name: "postgres.schema", Critical: true, Run: func(ctx context.Context) error {
			conn, err := connect(ctx)
			if err != nil {
				return fmt.Errorf("database connection failed")
			}
			defer func() { _ = conn.Close(ctx) }()
			var applied bool
			err = conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE id=$1)`, RequiredMigration).Scan(&applied)
			if err != nil {
				return fmt.Errorf("schema migration state unavailable")
			}
			if !applied {
				return fmt.Errorf("required migration %s is not applied", RequiredMigration)
			}
			return nil
		}},
	}
}

func HTTPProbe(name, endpoint string, critical bool, client *http.Client) Probe {
	return Probe{Name: name, Critical: critical, Run: func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("endpoint unavailable")
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 400 {
			return fmt.Errorf("endpoint returned HTTP %d", resp.StatusCode)
		}
		return nil
	}}
}

func WriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
