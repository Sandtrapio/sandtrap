package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	controllerapi "github.com/sandtrap/platform/internal/controller"
	"github.com/sandtrap/platform/internal/platformstatus"
)

func TestValueParsesFlagPairs(t *testing.T) {
	args := []string{"sandbox", "create", "--id", "sbx-1", "--namespace", "custom"}
	if got := value(args, "--id"); got != "sbx-1" {
		t.Fatalf("value(--id) = %q", got)
	}
	if got := value(args, "--namespace"); got != "custom" {
		t.Fatalf("value(--namespace) = %q", got)
	}
	if got := value(args, "--missing"); got != "" {
		t.Fatalf("value(--missing) = %q, want empty", got)
	}
}

func TestActorFromPrefersOwnerOverride(t *testing.T) {
	args := []string{"--owner", "remote-user"}
	if got := actorFrom(args, "local-user"); got != "remote-user" {
		t.Fatalf("actorFrom() = %q", got)
	}
	if got := actorFrom(nil, "local-user"); got != "local-user" {
		t.Fatalf("actorFrom() default = %q", got)
	}
}

func TestControllerURLUsesFlagThenEnvironment(t *testing.T) {
	t.Setenv("SANDTRAP_CONTROLLER_URL", "http://env-controller:9090")
	args := []string{"--controller-url", "http://flag-controller:8080"}
	if got := controllerURL(args); got != "http://flag-controller:8080" {
		t.Fatalf("controllerURL(flag) = %q", got)
	}
	if got := controllerURL(nil); got != "http://env-controller:9090" {
		t.Fatalf("controllerURL(env) = %q", got)
	}
	t.Setenv("SANDTRAP_CONTROLLER_URL", "")
	if got := controllerURL(nil); got != "http://127.0.0.1:8080" {
		t.Fatalf("controllerURL(default) = %q", got)
	}
}

func TestEnvOrReturnsFallback(t *testing.T) {
	t.Setenv("SANDTRAP_TEST_ENV", "configured")
	if got := envOr("SANDTRAP_TEST_ENV", "fallback"); got != "configured" {
		t.Fatalf("envOr() = %q", got)
	}
	t.Setenv("SANDTRAP_TEST_ENV", "")
	if got := envOr("SANDTRAP_TEST_ENV", "fallback"); got != "fallback" {
		t.Fatalf("envOr(fallback) = %q", got)
	}
}

func TestExpiryIntervalDefaultsAndOverrides(t *testing.T) {
	t.Setenv("SANDTRAP_EXPIRY_INTERVAL", "")
	if got := expiryInterval(); got != controllerapi.DefaultExpiryInterval {
		t.Fatalf("default = %s", got)
	}
	t.Setenv("SANDTRAP_EXPIRY_INTERVAL", "30s")
	if got := expiryInterval(); got != 30*time.Second {
		t.Fatalf("override = %s", got)
	}
	t.Setenv("SANDTRAP_EXPIRY_INTERVAL", "nope")
	if got := expiryInterval(); got != controllerapi.DefaultExpiryInterval {
		t.Fatalf("invalid = %s", got)
	}
}

func TestIdempotencyKeyUsesExplicitValue(t *testing.T) {
	args := []string{"--idempotency-key", "create-fixed-key"}
	if got := idempotencyKey(args, "create"); got != "create-fixed-key" {
		t.Fatalf("idempotencyKey() = %q", got)
	}
}

func TestIdempotencyKeyGeneratesPrefixedValue(t *testing.T) {
	got := idempotencyKey(nil, "destroy")
	if !strings.HasPrefix(got, "destroy-") || len(got) <= len("destroy-") {
		t.Fatalf("generated idempotency key = %q", got)
	}
}

func TestRenderPlatformStatusTable(t *testing.T) {
	report := platformstatus.Report{
		Status:            platformstatus.Degraded,
		ControllerVersion: "test",
		CheckedAt:         time.Date(2026, 8, 22, 4, 50, 0, 0, time.UTC),
		Checks: []platformstatus.Check{
			{Name: "db", Status: platformstatus.Unhealthy, Critical: true, LatencyMS: 12, Message: "timeout"},
		},
	}
	var buf bytes.Buffer
	renderPlatformStatusTable(&buf, report)
	output := buf.String()
	for _, want := range []string{"Platform: DEGRADED", "COMPONENT", "db", "timeout"} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q: %s", want, output)
		}
	}
}

func TestUsageMentionsHealthGateway(t *testing.T) {
	if !strings.Contains(usage, "sandtrap health-gateway") {
		t.Fatal("usage does not mention the health-gateway subcommand")
	}
}
