// Package runbook holds checks on shell snippets in the maintainer runbook.
package runbook

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const runbookPath = "../../../docs/operations/Maintainer Runbook — Control Plane and Telemetry.md"

// endpointLoop returns the retry loop that follows the "about 30 seconds" text.
func endpointLoop(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(runbookPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	i := strings.Index(text, "Retry for about 30 seconds.")
	if i < 0 {
		t.Fatal("endpoint retry text not found in the runbook")
	}
	block := regexp.MustCompile("(?s)```bash\n(.*?)```").FindStringSubmatch(text[i:])
	if block == nil {
		t.Fatal("endpoint retry loop not found in the runbook")
	}
	// Remove the indentation of the numbered list.
	lines := strings.Split(block[1], "\n")
	for n, l := range lines {
		lines[n] = strings.TrimPrefix(l, "   ")
	}
	return strings.Join(lines, "\n")
}

// runLoop runs the runbook loop with a stub kubectl that follows script: one
// line per call, "<exit code> <output>". The last line repeats.
func runLoop(t *testing.T, script []string) (string, int) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "script"), []byte(strings.Join(script, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
d=$(dirname "$0")
n=$(cat "$d/n" 2>/dev/null || echo 0)
n=$((n+1)); echo $n > "$d/n"
total=$(wc -l < "$d/script")
[ "$n" -gt "$total" ] && n=$total
line=$(sed -n "${n}p" "$d/script")
code=${line%% *}
rest=${line#* }
[ "$rest" = "$line" ] && rest=
printf '%b' "$rest"
exit "$code"
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	// Only the wait changes: the test must not sleep for real.
	loop := strings.ReplaceAll(endpointLoop(t), "sleep 3", "sleep 0")
	cmd := exec.CommandContext(context.Background(), bash, "-c", loop)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func TestEndpointLoopPassesWhenOnlyNewPodsRemain(t *testing.T) {
	out, code := runLoop(t, []string{`0 otel-collector-abc-1\n`})
	if code != 0 || !strings.Contains(out, "OK:") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestEndpointLoopWaitsForTheOldPodToGo(t *testing.T) {
	out, code := runLoop(t, []string{
		`0 otel-collector-opentelemetry-collector-xyz\notel-collector-abc-1\n`,
		`0 otel-collector-opentelemetry-collector-xyz\notel-collector-abc-1\n`,
		`0 otel-collector-abc-1\n`,
	})
	if code != 0 || !strings.Contains(out, "an old pod is still listed") || !strings.Contains(out, "OK:") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestEndpointLoopFailsWithOldPodOnly(t *testing.T) {
	out, code := runLoop(t, []string{`0 otel-collector-opentelemetry-collector-xyz\n`})
	if code == 0 || !strings.Contains(out, "FAIL") || !strings.Contains(out, "an old pod is still listed") || strings.Contains(out, "OK:") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestEndpointLoopFailsWithNoEndpointsAndSaysSo(t *testing.T) {
	out, code := runLoop(t, []string{`0`})
	if code == 0 || !strings.Contains(out, "no endpoints") || strings.Contains(out, "old pod") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

// kubectl that prints a good-looking list but exits non-zero must not pass.
func TestEndpointLoopIgnoresOutputOfAFailedKubectl(t *testing.T) {
	out, code := runLoop(t, []string{`1 otel-collector-abc-1\n`})
	if code == 0 || strings.Contains(out, "OK:") || !strings.Contains(out, "kubectl failed") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestEndpointLoopBoundsEachRequest(t *testing.T) {
	if !strings.Contains(endpointLoop(t), "--request-timeout=") {
		t.Fatal("kubectl in the loop has no --request-timeout")
	}
}
