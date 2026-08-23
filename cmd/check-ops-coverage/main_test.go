package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCoverProfileAggregatesFilesByPackage(t *testing.T) {
	profile := `mode: atomic
github.com/sandtrap/platform/internal/ops/host/host.go:10.1,20.2 6 1
github.com/sandtrap/platform/internal/ops/host/facts.go:4.1,8.2 4 0
github.com/sandtrap/platform/cmd/sandtrap-ops/main.go:1.1,8.2 7 1
github.com/sandtrap/platform/cmd/sandtrap-ops/main.go:10.1,14.2 3 0
`
	packages, err := parseCoverProfile(strings.NewReader(profile))
	if err != nil {
		t.Fatal(err)
	}
	if got := packages["github.com/sandtrap/platform/internal/ops/host"]; got != (coverage{covered: 6, total: 10}) {
		t.Fatalf("host coverage = %#v", got)
	}
	if got := packages[cliPackage]; got != (coverage{covered: 7, total: 10}) {
		t.Fatalf("CLI coverage = %#v", got)
	}
}

func TestThresholdViolationsAcceptExactThresholds(t *testing.T) {
	packages := map[string]coverage{
		"github.com/sandtrap/platform/internal/ops/host":    {covered: 8, total: 10},
		"github.com/sandtrap/platform/internal/ops/secrets": {covered: 80, total: 100},
		cliPackage: {covered: 7, total: 10},
	}
	if got := thresholdViolations(packages); len(got) != 0 {
		t.Fatalf("thresholdViolations() = %v, want none", got)
	}
}

func TestThresholdViolationsReportEachLowPackage(t *testing.T) {
	packages := map[string]coverage{
		"github.com/sandtrap/platform/internal/ops/host":     {covered: 79, total: 100},
		"github.com/sandtrap/platform/internal/ops/validate": {covered: 9, total: 10},
		cliPackage: {covered: 69, total: 100},
		"github.com/sandtrap/platform/internal/other": {covered: 0, total: 100},
	}
	got := strings.Join(thresholdViolations(packages), "\n")
	for _, packagePath := range []string{
		"github.com/sandtrap/platform/internal/ops/host",
		cliPackage,
	} {
		if !strings.Contains(got, packagePath) {
			t.Errorf("violations do not contain %q:\n%s", packagePath, got)
		}
	}
	if strings.Contains(got, "internal/other") || strings.Contains(got, "internal/ops/validate") {
		t.Fatalf("violations contain passing or unrelated package:\n%s", got)
	}
}

func TestThresholdViolationsRejectMissingRequiredData(t *testing.T) {
	got := strings.Join(thresholdViolations(map[string]coverage{}), "\n")
	if !strings.Contains(got, "no internal/ops package data") {
		t.Fatalf("missing ops diagnostic not found: %s", got)
	}
	if !strings.Contains(got, cliPackage+": no coverage data") {
		t.Fatalf("missing CLI diagnostic not found: %s", got)
	}
}

func TestParseCoverProfileRejectsMalformedProfiles(t *testing.T) {
	tests := []string{
		"",
		"github.com/example/file.go:1.1,2.1 1 1\n",
		"mode: atomic\nmissing-fields\n",
		"mode: atomic\ninvalid-location 1 1\n",
		"mode: atomic\ngithub.com/example/file.go:1.1,2.1 nope 1\n",
		"mode: atomic\ngithub.com/example/file.go:1.1,2.1 1 nope\n",
	}
	for _, profile := range tests {
		if _, err := parseCoverProfile(strings.NewReader(profile)); err == nil {
			t.Errorf("parseCoverProfile(%q) succeeded", profile)
		}
	}
}

func TestRunChecksProfile(t *testing.T) {
	profile := `mode: set
github.com/sandtrap/platform/internal/ops/host/host.go:1.1,2.1 8 1
github.com/sandtrap/platform/internal/ops/host/host.go:3.1,4.1 2 0
github.com/sandtrap/platform/cmd/sandtrap-ops/main.go:1.1,2.1 7 1
github.com/sandtrap/platform/cmd/sandtrap-ops/main.go:3.1,4.1 3 0
`
	profilePath := filepath.Join(t.TempDir(), "ops.cover")
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-profile", profilePath}, &stdout, &stderr); code != 0 {
		t.Fatalf("run() = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "thresholds met") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunFailsForLowCoverage(t *testing.T) {
	profile := `mode: set
github.com/sandtrap/platform/internal/ops/host/host.go:1.1,2.1 100 0
github.com/sandtrap/platform/cmd/sandtrap-ops/main.go:1.1,2.1 100 0
`
	profilePath := filepath.Join(t.TempDir(), "ops.cover")
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-profile", profilePath}, &bytes.Buffer{}, &bytes.Buffer{}); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
}
