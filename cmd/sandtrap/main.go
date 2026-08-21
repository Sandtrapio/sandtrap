package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	controllerapi "github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/kubernetes"
	"github.com/sandtrap/platform/internal/metadata"
	"github.com/sandtrap/platform/internal/migration"
	"github.com/sandtrap/platform/internal/platformstatus"
	"github.com/sandtrap/platform/internal/telemetry"
)

var version = "dev"

const usage = `sandtrap manages disposable sandbox environments.

Usage:
  sandtrap sandbox create --id <sandbox-id> [--owner <owner-id>]
  sandtrap sandbox inspect --id <sandbox-id>
  sandtrap sandbox destroy --id <sandbox-id>
  sandtrap sandbox list
  sandtrap migrate [--dir /migrations] [--lock-timeout 60s]
  sandtrap platform status [--output json] [--controller-url <url>]
  sandtrap telemetry query --sandbox <sandbox-id> --signal <logs|traces|metrics> --query <query>

The current binary validates platform contracts. Kubernetes reconciliation and backend
queries are supplied by the controller deployment configured in deploy/.`

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(usage)
		return
	}

	actor := localActor()
	if args[0] == "controller" {
		runController()
		return
	}
	if args[0] == "migrate" {
		runMigrations(args[1:])
		return
	}
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "platform status":
		platformStatus(args)
	case "telemetry query":
		sandboxID, signal, query := value(args, "--sandbox"), value(args, "--signal"), value(args, "--query")
		if sandboxID == "" || signal == "" || query == "" {
			fatal("telemetry query requires --sandbox, --signal, and --query")
		}
		request, err := telemetry.NewQueryRequest(actor, sandboxID, signal, query)
		if err != nil {
			fatal(err.Error())
		}
		fmt.Printf("validated %s query for sandbox %s as %s\n", request.Signal, request.SandboxID, request.ActorID)
	case "sandbox create", "sandbox inspect", "sandbox destroy":
		id := value(args, "--id")
		if id == "" {
			fatal("sandbox command requires --id")
		}
		fmt.Printf("validated sandbox %s request for %s as %s\n", args[1], id, actor)
	case "sandbox list":
		fmt.Printf("validated sandbox list request as %s\n", actor)
	default:
		fatal("unknown command\n\n" + usage)
	}
}

func runMigrations(args []string) {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	directory := flags.String("dir", "/migrations", "directory containing ordered SQL migrations")
	lockTimeout := flags.Duration("lock-timeout", 60*time.Second, "maximum time to wait for the migration advisory lock")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if flags.NArg() != 0 {
		fatal("migrate does not accept positional arguments")
	}
	if *lockTimeout <= 0 {
		fatal("migrate --lock-timeout must be positive")
	}
	connectionConfig, err := pgx.ParseConfig("")
	if err != nil {
		fatal("PostgreSQL environment configuration is invalid")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := migration.Run(ctx, connectionConfig, migration.Config{
		Directory:   *directory,
		LockTimeout: *lockTimeout,
		Logf:        func(format string, values ...any) { fmt.Printf(format+"\n", values...) },
	}); err != nil {
		fatal(err.Error())
	}
}

func runController() {
	checker := &platformstatus.Checker{Version: version, PerCheckTimeout: 2 * time.Second, OverallTimeout: 8 * time.Second}
	checker.Probes = append(checker.Probes, platformstatus.Probe{Name: "controller.process", Critical: true, Run: func(context.Context) error { return nil }})
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL != "" {
		checker.Probes = append(checker.Probes, platformstatus.PostgresProbes(databaseURL)...)
	} else {
		checker.Probes = append(checker.Probes, platformstatus.Probe{Name: "postgres.connection", Critical: true, Run: func(context.Context) error { return fmt.Errorf("DATABASE_URL is not configured") }}, platformstatus.Probe{Name: "postgres.schema", Critical: true, Run: func(context.Context) error { return fmt.Errorf("database is not configured") }})
	}
	if kube, err := platformstatus.InClusterKubernetesClient(); err == nil {
		checker.Probes = append(checker.Probes, kube.Probes()...)
	} else {
		checker.Probes = append(checker.Probes, platformstatus.Probe{Name: "kubernetes.api", Critical: true, Run: func(context.Context) error { return err }})
	}
	client := &http.Client{}
	checker.Probes = append(checker.Probes,
		platformstatus.HTTPProbe("backend.loki", envOr("LOKI_HEALTH_URL", "http://loki-gateway/loki/api/v1/status/buildinfo"), false, client),
		platformstatus.HTTPProbe("backend.tempo", envOr("TEMPO_HEALTH_URL", "http://tempo:3200/ready"), false, client),
		platformstatus.HTTPProbe("backend.prometheus", envOr("PROMETHEUS_HEALTH_URL", "http://prometheus-server/-/ready"), false, client),
		platformstatus.HTTPProbe("backend.otel_collector", envOr("OTEL_COLLECTOR_HEALTH_URL", "http://otel-collector-opentelemetry-collector:13133/"), false, client),
	)
	mux := http.NewServeMux()
	platformstatus.Handler{Checker: checker}.Register(mux)

	var pool *pgxpool.Pool
	var sandboxService *controllerapi.SandboxService
	if databaseURL != "" {
		var err error
		pool, err = pgxpool.New(context.Background(), databaseURL)
		if err == nil {
			if namespaces, kubeErr := kubernetes.NewInCluster(); kubeErr == nil {
				sandboxService = &controllerapi.SandboxService{Repository: metadata.NewStore(pool), Namespaces: namespaces}
			} else {
				fmt.Println("sandbox API disabled: Kubernetes service account is unavailable")
			}
		} else {
			fmt.Println("sandbox API disabled: database configuration is invalid")
		}
	}
	if pool != nil {
		defer pool.Close()
	}
	controllerapi.SandboxHandler{Service: sandboxService}.Register(mux)

	fmt.Println("controller listening on :8080")
	if err := http.ListenAndServe(":8080", mux); err != nil {
		fatal(err.Error())
	}
}

func platformStatus(args []string) {
	output := value(args, "--output")
	if output != "" && output != "json" && output != "table" {
		fatal("platform status --output must be json or table")
	}
	base := value(args, "--controller-url")
	if base == "" {
		base = envOr("SANDTRAP_CONTROLLER_URL", "http://127.0.0.1:8080")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/platform/status", nil)
	if err != nil {
		fatal("invalid controller URL")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatal("controller status endpoint is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fatal(fmt.Sprintf("controller status endpoint returned HTTP %d", resp.StatusCode))
	}
	var report platformstatus.Report
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		fatal("controller returned an invalid status response")
	}
	if output == "json" {
		data, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(data))
	} else {
		fmt.Printf("Platform: %s  Checked: %s  Controller: %s\n", strings.ToUpper(string(report.Status)), report.CheckedAt.Format(time.RFC3339), report.ControllerVersion)
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "COMPONENT\tSTATUS\tCRITICAL\tLATENCY\tMESSAGE")
		sort.SliceStable(report.Checks, func(i, j int) bool { return report.Checks[i].Name < report.Checks[j].Name })
		for _, c := range report.Checks {
			fmt.Fprintf(w, "%s\t%s\t%t\t%dms\t%s\n", c.Name, c.Status, c.Critical, c.LatencyMS, c.Message)
		}
		_ = w.Flush()
	}
	if report.Status != platformstatus.Healthy {
		os.Exit(1)
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func localActor() string {
	current, err := user.Current()
	if err == nil && current.Username != "" {
		return current.Username
	}
	return "unknown-local-user"
}

func value(args []string, flag string) string {
	for i := range args {
		if args[i] == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(2)
}
