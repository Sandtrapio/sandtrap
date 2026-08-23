package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	"github.com/sandtrap/platform/internal/catalog"
	controllerapi "github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/controllerclient"
	"github.com/sandtrap/platform/internal/kubernetes"
	"github.com/sandtrap/platform/internal/metadata"
	"github.com/sandtrap/platform/internal/migration"
	"github.com/sandtrap/platform/internal/platformstatus"
)

var version = "dev"

const usage = `sandtrap manages disposable sandbox environments.

Usage:
  sandtrap sandbox create --id <sandbox-id> [--namespace <name>] [--owner <owner-id>] [--idempotency-key <key>] [--controller-url <url>]
  sandtrap sandbox inspect --id <sandbox-id> [--owner <owner-id>] [--controller-url <url>]
  sandtrap sandbox destroy --id <sandbox-id> [--owner <owner-id>] [--idempotency-key <key>] [--controller-url <url>]
  sandtrap sandbox list [--owner <owner-id>] [--controller-url <url>]
  sandtrap resource create --sandbox <sandbox-id> --kind <catalog-kind> [--owner <owner-id>] [--idempotency-key <key>] [--controller-url <url>]
  sandtrap migrate [--dir /migrations] [--lock-timeout 60s]
  sandtrap platform status [--output json] [--controller-url <url>]
  sandtrap telemetry query --sandbox <sandbox-id> --signal <logs|traces|metrics> --query <query> [--owner <owner-id>] [--controller-url <url>]

Sandbox, resource, and telemetry commands call the controller HTTP API. Set --controller-url or
SANDTRAP_CONTROLLER_URL (default http://127.0.0.1:8080). Mutating calls accept
--idempotency-key; --owner overrides the local actor sent as X-Sandtrap-Actor-ID.
Catalog kinds require an immutable image digest (see fixtures/*/catalog.json and
SANDTRAP_CATALOG_DIGEST_<kind>).`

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
		telemetryQuery(args, actor)
	case "sandbox create":
		sandboxCreate(args, actor)
	case "sandbox inspect":
		sandboxInspect(args, actor)
	case "sandbox destroy":
		sandboxDestroy(args, actor)
	case "sandbox list":
		sandboxList(args, actor)
	case "resource create":
		resourceCreate(args, actor)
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
				store := metadata.NewStore(pool)
				catalogRoot := envOr("SANDTRAP_CATALOG_ROOT", "fixtures")
				registry, catalogErr := catalog.LoadRegistry(catalogRoot, catalog.DigestOverridesFromEnv())
				if catalogErr != nil {
					fmt.Printf("sandbox API enabled without catalog workloads: %v\n", catalogErr)
				}
				sandboxService = &controllerapi.SandboxService{
					Repository: store,
					Namespaces: namespaces,
					Workloads:  namespaces,
					Catalog:    registry,
					Logs:       controllerapi.LokiLogQuerier{BaseURL: envOr("LOKI_URL", "http://loki-gateway"), HTTPClient: client},
					Traces:     controllerapi.TempoTraceQuerier{BaseURL: envOr("TEMPO_URL", "http://tempo:3200"), HTTPClient: client},
					Metrics:    controllerapi.PrometheusMetricsQuerier{BaseURL: envOr("PROMETHEUS_URL", "http://prometheus-server"), HTTPClient: client},
				}
				if catalogErr != nil {
					sandboxService.Catalog = nil
					sandboxService.Workloads = nil
				}
				go controllerapi.ExpiryScheduler{
					Reconciler: controllerapi.Reconciler{Repository: store, Namespaces: namespaces, Now: time.Now},
					Interval:   expiryInterval(),
					Logf:       func(format string, values ...any) { fmt.Printf(format+"\n", values...) },
				}.Run(ctx)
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

	server := &http.Server{Addr: ":8080", Handler: mux}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	fmt.Println("controller listening on :8080")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal(err.Error())
	}
}

func expiryInterval() time.Duration {
	raw := strings.TrimSpace(os.Getenv("SANDTRAP_EXPIRY_INTERVAL"))
	if raw == "" {
		return controllerapi.DefaultExpiryInterval
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval <= 0 {
		fmt.Printf("ignoring invalid SANDTRAP_EXPIRY_INTERVAL %q; using %s\n", raw, controllerapi.DefaultExpiryInterval)
		return controllerapi.DefaultExpiryInterval
	}
	return interval
}

func platformStatus(args []string) {
	output := value(args, "--output")
	if output != "" && output != "json" && output != "table" {
		fatal("platform status --output must be json or table")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(controllerURL(args), "/")+"/api/v1/platform/status", nil)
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
		renderPlatformStatusTable(os.Stdout, report)
	}
	if report.Status != platformstatus.Healthy {
		os.Exit(1)
	}
}

func renderPlatformStatusTable(w io.Writer, report platformstatus.Report) {
	fmt.Fprintf(w, "Platform: %s  Checked: %s  Controller: %s\n", strings.ToUpper(string(report.Status)), report.CheckedAt.Format(time.RFC3339), report.ControllerVersion)
	tab := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tab, "COMPONENT\tSTATUS\tCRITICAL\tLATENCY\tMESSAGE")
	sort.SliceStable(report.Checks, func(i, j int) bool { return report.Checks[i].Name < report.Checks[j].Name })
	for _, c := range report.Checks {
		fmt.Fprintf(tab, "%s\t%s\t%t\t%dms\t%s\n", c.Name, c.Status, c.Critical, c.LatencyMS, c.Message)
	}
	_ = tab.Flush()
}


func sandboxCreate(args []string, defaultActor string) {
	actor := actorFrom(args, defaultActor)
	id := value(args, "--id")
	if id == "" {
		fatal("sandbox create requires --id")
	}
	client := controllerClient(args, actor)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, status, err := client.Create(ctx, id, value(args, "--namespace"), idempotencyKey(args, "create"))
	if err != nil {
		fatal(err.Error())
	}
	printJSON(view)
	if status == http.StatusCreated {
		fmt.Fprintf(os.Stderr, "created sandbox %s\n", id)
	}
}

func sandboxInspect(args []string, defaultActor string) {
	id := value(args, "--id")
	if id == "" {
		fatal("sandbox inspect requires --id")
	}
	client := controllerClient(args, actorFrom(args, defaultActor))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	view, err := client.Inspect(ctx, id)
	if err != nil {
		fatal(err.Error())
	}
	printJSON(view)
}

func sandboxDestroy(args []string, defaultActor string) {
	id := value(args, "--id")
	if id == "" {
		fatal("sandbox destroy requires --id")
	}
	client := controllerClient(args, actorFrom(args, defaultActor))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, err := client.Destroy(ctx, id, idempotencyKey(args, "destroy"))
	if err != nil {
		fatal(err.Error())
	}
	printJSON(view)
}

func sandboxList(args []string, defaultActor string) {
	client := controllerClient(args, actorFrom(args, defaultActor))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sandboxes, err := client.List(ctx)
	if err != nil {
		fatal(err.Error())
	}
	if value(args, "--output") == "json" {
		printJSON(map[string]any{"sandboxes": sandboxes})
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAMESPACE\tSTATE\tOWNER")
	for _, sandbox := range sandboxes {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", sandbox.ID, sandbox.Namespace, sandbox.State, sandbox.OwnerID)
	}
	_ = w.Flush()
}

func resourceCreate(args []string, defaultActor string) {
	sandboxID, kind := value(args, "--sandbox"), value(args, "--kind")
	if sandboxID == "" || kind == "" {
		fatal("resource create requires --sandbox and --kind")
	}
	client := controllerClient(args, actorFrom(args, defaultActor))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, status, err := client.ProvisionResource(ctx, sandboxID, kind, idempotencyKey(args, "resource-"+kind))
	if err != nil {
		fatal(err.Error())
	}
	printJSON(view)
	if status == http.StatusCreated {
		fmt.Fprintf(os.Stderr, "provisioned %s in sandbox %s\n", kind, sandboxID)
	}
}

func telemetryQuery(args []string, defaultActor string) {
	sandboxID, signal, query := value(args, "--sandbox"), value(args, "--signal"), value(args, "--query")
	if sandboxID == "" || signal == "" || query == "" {
		fatal("telemetry query requires --sandbox, --signal, and --query")
	}
	client := controllerClient(args, actorFrom(args, defaultActor))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := client.QueryTelemetry(ctx, sandboxID, signal, query)
	if err != nil {
		fatal(err.Error())
	}
	printJSON(result)
}

func controllerClient(args []string, actor string) *controllerclient.Client {
	return &controllerclient.Client{
		BaseURL: controllerURL(args),
		ActorID: actor,
	}
}

func controllerURL(args []string) string {
	base := value(args, "--controller-url")
	if base == "" {
		base = envOr("SANDTRAP_CONTROLLER_URL", "http://127.0.0.1:8080")
	}
	return base
}

func actorFrom(args []string, defaultActor string) string {
	if owner := value(args, "--owner"); owner != "" {
		return owner
	}
	return defaultActor
}

func idempotencyKey(args []string, action string) string {
	if key := value(args, "--idempotency-key"); key != "" {
		return key
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		fatal("could not generate idempotency key")
	}
	return action + "-" + hex.EncodeToString(buf)
}

func printJSON(value any) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fatal("could not encode response")
	}
	fmt.Println(string(data))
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
