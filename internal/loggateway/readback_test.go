package loggateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Stage 1 read-back in the runbook (section 10.1, step 7) is the jq program
// infra/loggateway-readback.jq. These tests run it with the real jq against
// synthetic Loki responses. A reviewer showed that the earlier projection, which
// printed stream labels only, gave the same output for one record and for two.

const oldProjection = `[.data.result[] | .stream | {telemetry_origin, sandbox_id, service_name}]`

type stream struct {
	labels map[string]string
	lines  []string
}

func lokiResponse(t *testing.T, streams ...stream) []byte {
	t.Helper()
	var result []any
	for _, s := range streams {
		var values [][]string
		for i, l := range s.lines {
			values = append(values, []string{fmt.Sprintf("%d", 1700000000000000000+i), l})
		}
		result = append(result, map[string]any{"stream": s.labels, "values": values})
	}
	b, err := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": result}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jq(t *testing.T, input []byte, args ...string) string {
	t.Helper()
	path, err := exec.LookPath("jq")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("jq not found in CI")
		}
		t.Skip("jq not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = bytes.NewReader(input)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("jq %v: %v: %s", args, err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

func readback(t *testing.T, markers string, input []byte) string {
	t.Helper()
	prog := filepath.Join(repoRoot(t), "infra", "loggateway-readback.jq")
	return jq(t, input, "-r", "--arg", "markers", markers, "-f", prog)
}

func TestReadbackProjectionTellsOneRecordFromTwo(t *testing.T) {
	ext := map[string]string{"telemetry_origin": "external", "service_name": "sb164-check"}
	one := lokiResponse(t, stream{ext, []string{"M-external"}})
	two := lokiResponse(t, stream{ext, []string{"M-external", "M-sandbox"}})

	// The defect: the old projection prints the same thing for both.
	if a, b := jq(t, one, "-c", oldProjection), jq(t, two, "-c", oldProjection); a != b {
		t.Fatalf("the old projection was expected to be blind to the difference:\n%s\n%s", a, b)
	}

	gotOne := readback(t, "M-external,M-sandbox", one)
	gotTwo := readback(t, "M-external,M-sandbox", two)
	t.Logf("one record:\n%s\ntwo records:\n%s", gotOne, gotTwo)
	if gotOne == gotTwo {
		t.Fatal("the new check prints the same for one and two records")
	}
	if !strings.HasSuffix(gotOne, "FAIL") || !strings.Contains(gotOne, "M-sandbox records=0") {
		t.Errorf("one record must fail, missing M-sandbox: %s", gotOne)
	}
	if !strings.HasSuffix(gotTwo, "PASS") {
		t.Errorf("two external records must pass: %s", gotTwo)
	}
}

func TestReadbackRequiresExternalOriginAndNoSandboxID(t *testing.T) {
	ext := map[string]string{"telemetry_origin": "external", "service_name": "sb164-check"}
	cases := []struct {
		name string
		in   []byte
		want string // last line
	}{
		{"both in one external stream", lokiResponse(t, stream{ext, []string{"M-external", "M-sandbox"}}), "PASS"},
		{"both in separate external streams", lokiResponse(t,
			stream{ext, []string{"M-external"}},
			stream{map[string]string{"telemetry_origin": "external", "service_name": "other"}, []string{"M-sandbox"}}), "PASS"},
		{"a marker stored under the claimed sandbox origin", lokiResponse(t,
			stream{ext, []string{"M-external"}},
			stream{map[string]string{"telemetry_origin": "sandbox", "service_name": "sb164-check"}, []string{"M-sandbox"}}), "FAIL"},
		{"a marker stored with a sandbox_id", lokiResponse(t,
			stream{ext, []string{"M-external"}},
			stream{map[string]string{"telemetry_origin": "external", "sandbox_id": "sbx-x"}, []string{"M-sandbox"}}), "FAIL"},
		{"a marker with no origin label", lokiResponse(t,
			stream{ext, []string{"M-external"}},
			stream{map[string]string{"service_name": "sb164-check"}, []string{"M-sandbox"}}), "FAIL"},
		{"an unrelated record does not count", lokiResponse(t, stream{ext, []string{"M-external", "something else"}}), "FAIL"},
		{"no result", lokiResponse(t), "FAIL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := readback(t, "M-external,M-sandbox", c.in)
			lines := strings.Split(got, "\n")
			if last := lines[len(lines)-1]; last != c.want {
				t.Errorf("last line = %q, want %q; full output:\n%s", last, c.want, got)
			}
		})
	}
}

// The reviewer's reproduction: both markers are stored as external, and a second
// copy of the sandbox probe is stored under origin sandbox. Selecting by
// telemetry_origin="external" before the check hides that copy and gives PASS.
func TestReadbackFailsWhenAMarkerAlsoAppearsUnderAnotherOrigin(t *testing.T) {
	ext := map[string]string{"telemetry_origin": "external", "service_name": "sb164-check"}
	wrong := map[string]string{"telemetry_origin": "sandbox", "service_name": "sb164-check"}
	full := lokiResponse(t,
		stream{ext, []string{"M-external", "M-sandbox"}},
		stream{wrong, []string{"M-sandbox"}})

	got := readback(t, "M-external,M-sandbox", full)
	t.Logf("selected by service name and marker, any origin:\n%s", got)
	if !strings.HasSuffix(got, "FAIL") || !strings.Contains(got, "M-sandbox records=2 external=1") {
		t.Errorf("a wrong-origin copy must fail the check: %s", got)
	}

	// What the old selector did: Loki returns only the external streams.
	filtered := jq(t, full, "-c", `.data.result |= map(select(.stream.telemetry_origin == "external"))`)
	hidden := readback(t, "M-external,M-sandbox", []byte(filtered))
	t.Logf("selected by telemetry_origin=\"external\" first:\n%s", hidden)
	if !strings.HasSuffix(hidden, "PASS") {
		t.Errorf("expected the origin-filtered response to pass, which is why the runbook must not filter: %s", hidden)
	}
}

func TestRunbookUsesTheReadbackProgram(t *testing.T) {
	rb := string(readFile(t, "docs", "operations", "Maintainer Runbook — Control Plane and Telemetry.md"))
	if !strings.Contains(rb, "infra/loggateway-readback.jq") {
		t.Error("the runbook does not use infra/loggateway-readback.jq")
	}
	if strings.Contains(rb, "{telemetry_origin, sandbox_id, service_name}") {
		t.Error("the runbook still has the old label-only projection")
	}
	// The selector must not filter by origin: a wrong-origin copy would be hidden from the check.
	if strings.Contains(rb, `query={telemetry_origin="external"}`) {
		t.Error("the runbook read-back selects by origin")
	}
	if !strings.Contains(rb, `query={service_name="sb164-check"} |=`) {
		t.Error("the runbook read-back does not select the probe by service name and marker")
	}
}

// The sender guidance for the SB-169 forwarder must not present the batch
// processor as bounding bytes or pacing, and must mark itself as unverified here.
func TestRunbookSenderGuidanceIsMarkedAsInputToSB169(t *testing.T) {
	rb := string(readFile(t, "docs", "operations", "Maintainer Runbook — Control Plane and Telemetry.md"))
	for _, want := range []string{
		"input to SB-169, not verified here",
		"reduce `429`s and do not prevent them",
		"`413`, as permanent",
	} {
		if !strings.Contains(rb, want) {
			t.Errorf("runbook sender guidance lacks %q", want)
		}
	}
	if strings.Contains(rb, "send_batch_max_size` set for 256 KiB does this") {
		t.Error("the runbook still says the batch processor meets the sender contract")
	}
}
