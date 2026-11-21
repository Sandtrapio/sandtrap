package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

const (
	opsPackageMarker = "internal/ops"
	opsThreshold     = 80
	cliPackage       = "github.com/sandtrap/platform/cmd/sandtrap-ops"
	cliThreshold     = 70
)

type coverage struct {
	covered int
	total   int
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check-ops-coverage", flag.ContinueOnError)
	flags.SetOutput(stderr)
	profilePath := flags.String("profile", "", "Go coverprofile to check")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *profilePath == "" {
		fmt.Fprintln(stderr, "usage: check-ops-coverage -profile <coverprofile>")
		return 2
	}

	profile, err := os.Open(*profilePath)
	if err != nil {
		fmt.Fprintf(stderr, "open coverage profile: %v\n", err)
		return 1
	}
	defer func() { _ = profile.Close() }()

	packages, err := parseCoverProfile(profile)
	if err != nil {
		fmt.Fprintf(stderr, "parse coverage profile: %v\n", err)
		return 1
	}
	violations := thresholdViolations(packages)
	if len(violations) != 0 {
		for _, violation := range violations {
			fmt.Fprintln(stderr, violation)
		}
		return 1
	}
	fmt.Fprintln(stdout, "ops coverage thresholds met")
	return 0
}

func parseCoverProfile(r io.Reader) (map[string]coverage, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		return nil, fmt.Errorf("profile is empty")
	}
	if !strings.HasPrefix(scanner.Text(), "mode: ") {
		return nil, fmt.Errorf("missing mode header")
	}

	packages := make(map[string]coverage)
	lineNumber := 1
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: expected coverage block, statement count, and execution count", lineNumber)
		}
		colon := strings.LastIndex(fields[0], ":")
		if colon <= 0 {
			return nil, fmt.Errorf("line %d: invalid coverage block location", lineNumber)
		}
		statementCount, err := strconv.Atoi(fields[1])
		if err != nil || statementCount < 0 {
			return nil, fmt.Errorf("line %d: invalid statement count", lineNumber)
		}
		executionCount, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || executionCount < 0 {
			return nil, fmt.Errorf("line %d: invalid execution count", lineNumber)
		}

		packagePath := path.Dir(fields[0][:colon])
		summary := packages[packagePath]
		summary.total += statementCount
		if executionCount > 0 {
			summary.covered += statementCount
		}
		packages[packagePath] = summary
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return packages, nil
}

func thresholdViolations(packages map[string]coverage) []string {
	var violations []string
	foundOps := false
	for packagePath, summary := range packages {
		if !strings.Contains(packagePath, opsPackageMarker) {
			continue
		}
		foundOps = true
		if belowThreshold(summary, opsThreshold) {
			violations = append(violations, formatViolation(packagePath, summary, opsThreshold))
		}
	}
	if !foundOps {
		violations = append(violations, "coverage profile contains no internal/ops package data")
	}

	summary, foundCLI := packages[cliPackage]
	if !foundCLI {
		violations = append(violations, fmt.Sprintf("%s: no coverage data (minimum %d%%)", cliPackage, cliThreshold))
	} else if belowThreshold(summary, cliThreshold) {
		violations = append(violations, formatViolation(cliPackage, summary, cliThreshold))
	}
	sort.Strings(violations)
	return violations
}

func belowThreshold(summary coverage, threshold int) bool {
	return summary.total == 0 || summary.covered*100 < threshold*summary.total
}

func formatViolation(packagePath string, summary coverage, threshold int) string {
	percent := 0.0
	if summary.total > 0 {
		percent = float64(summary.covered) * 100 / float64(summary.total)
	}
	return fmt.Sprintf("%s: %.1f%% coverage is below %d%%", packagePath, percent, threshold)
}
