// Package ciconfig tests what the GitHub workflows and test-local.sh do, from the outside.
package ciconfig

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var workflowFiles = []string{"pipeline.yml", "test.yml", "web-ci.yml", "web.yml"}

type trigger struct {
	Types    []string `yaml:"types"`
	Branches []string `yaml:"branches"`
}

type step struct {
	Name             string            `yaml:"name"`
	If               string            `yaml:"if"`
	Run              string            `yaml:"run"`
	Env              map[string]string `yaml:"env"`
	WorkingDirectory string            `yaml:"working-directory"`
}

type job struct {
	If       string            `yaml:"if"`
	Env      map[string]string `yaml:"env"`
	Steps    []step            `yaml:"steps"`
	Services map[string]any    `yaml:"services"`
	With     map[string]any    `yaml:"with"`
}

type workflow struct {
	On          map[string]*trigger `yaml:"on"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress string `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]job `yaml:"jobs"`
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func loadWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

// event is the part of a GitHub event these workflows look at.
type event struct {
	name   string // pull_request, push or workflow_dispatch
	action string // pull_request activity type
	draft  bool
	ref    string
	runID  string
}

func pullRequest(action string, draft bool, number, runID string) event {
	return event{name: "pull_request", action: action, draft: draft, ref: "refs/pull/" + number + "/merge", runID: runID}
}

func (e event) lookup(t *testing.T, path string) any {
	t.Helper()
	switch path {
	case "github.event_name":
		return e.name
	case "github.ref":
		return e.ref
	case "github.run_id":
		return e.runID
	case "github.event.pull_request.draft":
		if e.name != "pull_request" {
			return nil
		}
		return e.draft
	}
	t.Fatalf("unknown expression context %q", path)
	return nil
}

// triggers follows GitHub: a pull_request trigger without types means opened, synchronize and reopened.
// Path filters are not modelled.
func (w workflow) triggers(e event) bool {
	on, ok := w.On[e.name]
	if !ok {
		return false
	}
	switch e.name {
	case "pull_request":
		types := []string{"opened", "synchronize", "reopened"}
		if on != nil && len(on.Types) > 0 {
			types = on.Types
		}
		return slices.Contains(types, e.action)
	case "push":
		return on == nil || len(on.Branches) == 0 || slices.Contains(on.Branches, strings.TrimPrefix(e.ref, "refs/heads/"))
	}
	return true
}

// eval handles the expressions these workflows use: context paths, 'strings', true, ==, !=, && and ||.
// As in GitHub, && and || return one of their operands.
func eval(t *testing.T, expression string, e event) any {
	t.Helper()
	if parts := strings.SplitN(expression, "||", 2); len(parts) == 2 {
		if left := eval(t, parts[0], e); truthy(left) {
			return left
		}
		return eval(t, parts[1], e)
	}
	if parts := strings.SplitN(expression, "&&", 2); len(parts) == 2 {
		if left := eval(t, parts[0], e); !truthy(left) {
			return left
		}
		return eval(t, parts[1], e)
	}
	if parts := strings.SplitN(expression, "!=", 2); len(parts) == 2 {
		return eval(t, parts[0], e) != eval(t, parts[1], e)
	}
	if parts := strings.SplitN(expression, "==", 2); len(parts) == 2 {
		return eval(t, parts[0], e) == eval(t, parts[1], e)
	}
	term := strings.TrimSpace(expression)
	switch {
	case term == "true":
		return true
	case term == "false":
		return false
	case len(term) >= 2 && strings.HasPrefix(term, "'") && strings.HasSuffix(term, "'"):
		return term[1 : len(term)-1]
	case strings.ContainsAny(term, "()! "):
		t.Fatalf("unsupported expression %q", term)
	}
	return e.lookup(t, term)
}

func truthy(v any) bool {
	return v != nil && v != false && v != ""
}

// render expands every ${{ }} in a workflow value.
func render(t *testing.T, value string, e event) string {
	t.Helper()
	var out strings.Builder
	for {
		before, rest, found := strings.Cut(value, "${{")
		out.WriteString(before)
		if !found {
			return out.String()
		}
		expression, after, closed := strings.Cut(rest, "}}")
		if !closed {
			t.Fatalf("unclosed expression in %q", value)
		}
		switch v := eval(t, expression, e).(type) {
		case string:
			out.WriteString(v)
		case bool:
			if v {
				out.WriteString("true")
			} else {
				out.WriteString("false")
			}
		}
		value = after
	}
}

// jobsRun lists the jobs whose own condition lets them run for the event.
func (w workflow) jobsRun(t *testing.T, e event) []string {
	t.Helper()
	var names []string
	for name, j := range w.Jobs {
		if j.If == "" || truthy(eval(t, j.If, e)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func TestReadyPullRequestRunsEveryJob(t *testing.T) {
	for _, file := range workflowFiles {
		w := loadWorkflow(t, file)
		for _, action := range []string{"opened", "synchronize", "reopened", "ready_for_review"} {
			e := pullRequest(action, false, "74", "1")
			if !w.triggers(e) {
				t.Errorf("%s: %s does not trigger", file, action)
			}
			if got := w.jobsRun(t, e); len(got) != len(w.Jobs) {
				t.Errorf("%s: %s runs only %v", file, action, got)
			}
		}
	}
}

func TestDraftPullRequestRunsNoJob(t *testing.T) {
	for _, file := range workflowFiles {
		w := loadWorkflow(t, file)
		for _, action := range []string{"opened", "synchronize", "reopened", "converted_to_draft"} {
			if got := w.jobsRun(t, pullRequest(action, true, "74", "1")); len(got) != 0 {
				t.Errorf("%s: %s on a draft runs %v", file, action, got)
			}
		}
	}
}

func TestConvertingToDraftCancelsTheRunInProgress(t *testing.T) {
	for _, file := range workflowFiles {
		w := loadWorkflow(t, file)
		running := pullRequest("synchronize", false, "74", "1")
		converted := pullRequest("converted_to_draft", true, "74", "2")
		if !w.triggers(converted) {
			t.Errorf("%s: converted_to_draft starts no run, so nothing cancels the one in progress", file)
		}
		if a, b := render(t, w.Concurrency.Group, running), render(t, w.Concurrency.Group, converted); a != b {
			t.Errorf("%s: group %q does not supersede %q", file, b, a)
		}
		if got := render(t, w.Concurrency.CancelInProgress, converted); got != "true" {
			t.Errorf("%s: cancel-in-progress = %q on converted_to_draft", file, got)
		}
	}
}

// GitHub keeps one pending run per concurrency group and replaces it when another arrives, even with
// cancel-in-progress off. So a push or manual run is only safe from that in a group of its own.
func TestPushAndManualRunsAreNeverCancelledOrReplaced(t *testing.T) {
	for _, file := range workflowFiles {
		w := loadWorkflow(t, file)
		for _, name := range []string{"push", "workflow_dispatch"} {
			first := event{name: name, ref: "refs/heads/master", runID: "1"}
			second := event{name: name, ref: "refs/heads/master", runID: "2"}
			if !w.triggers(first) {
				continue
			}
			if group := render(t, w.Concurrency.Group, first); group == render(t, w.Concurrency.Group, second) {
				t.Errorf("%s: two %s runs share group %q", file, name, group)
			}
			if got := render(t, w.Concurrency.CancelInProgress, second); got != "false" {
				t.Errorf("%s: cancel-in-progress = %q on %s", file, got, name)
			}
		}
	}
}

func TestOnlyRunsOfOnePullRequestAndWorkflowShareAGroup(t *testing.T) {
	seen := map[string]string{}
	for _, file := range workflowFiles {
		w := loadWorkflow(t, file)
		for _, number := range []string{"74", "75"} {
			older := render(t, w.Concurrency.Group, pullRequest("synchronize", false, number, "1"))
			newer := pullRequest("reopened", false, number, "2")
			if group := render(t, w.Concurrency.Group, newer); group != older {
				t.Errorf("%s: PR %s has groups %q and %q", file, number, older, group)
			}
			if got := render(t, w.Concurrency.CancelInProgress, newer); got != "true" {
				t.Errorf("%s: cancel-in-progress = %q on a new pull request run", file, got)
			}
			if owner, taken := seen[older]; taken {
				t.Errorf("group %q is shared by %s and %s PR %s", older, owner, file, number)
			}
			seen[older] = file + " PR " + number
		}
	}
}

// Nothing enforces an up-to-date branch or the Test jobs before a merge (contributions.md), so the
// run on the merged commit is the only one guaranteed to see the combination that landed.
func TestMergedCommitRunsEveryTestJob(t *testing.T) {
	w := loadWorkflow(t, "test.yml")
	push := event{name: "push", ref: "refs/heads/master", runID: "1"}
	if !w.triggers(push) {
		t.Fatal("test.yml does not run on push to master")
	}
	if got := w.jobsRun(t, push); len(got) != len(w.Jobs) {
		t.Errorf("push to master runs only %v", got)
	}
	if w.triggers(event{name: "push", ref: "refs/heads/feature/x", runID: "1"}) {
		t.Error("test.yml also runs on a branch push, on top of the pull request run")
	}
}

// GitHub bills every job separately and rounds each up to a whole minute, so test.yml runs all its
// checks as steps of one job (SB-413). Each keeps the name of the job it came from, and each runs
// even after an earlier step failed, so one failure neither hides the others nor loses its name.
func TestTestWorkflowRunsEveryCheckAsAStepOfOneJob(t *testing.T) {
	w := loadWorkflow(t, "test.yml")
	if len(w.Jobs) != 1 {
		t.Fatalf("test.yml has %d jobs, want 1", len(w.Jobs))
	}
	j, ok := w.Jobs["test"]
	if !ok {
		t.Fatal("test.yml: the job id must be `test`")
	}
	if _, ok := j.Services["postgres"]; !ok {
		t.Error("test.yml: the postgres service container is missing")
	}
	want := map[string]string{
		"Build":          "go build ./...",
		"Run unit tests": "go test ./...",
		"Show the log gateway read-back check on one and two records": "-run Readback",
		"Run ops race tests":                               "go test -race ./internal/ops/... ./cmd/sandtrap-ops/...",
		"Enforce ops coverage":                             "check-ops-coverage",
		"Run fixture tests":                                "fixtures/dependency-emulator",
		"Catalog package tests":                            "./internal/catalog/...",
		"Fixture module tests":                             "fixtures/http-api",
		"Catalog entries present":                          "catalog.json",
		"Controller domain tests":                          "./internal/controllerclient/...",
		"Controller race tests":                            "go test -race ./internal/controller/... ./internal/kubernetes/...",
		"Run PostgreSQL integration tests":                 "-p 1 ./internal/migration/ ./internal/metadata/",
		"Run the gateway against the real collector image": "-run Docker",
	}
	have := map[string]step{}
	for _, s := range j.Steps {
		if s.Name != "" {
			have[s.Name] = s
		}
	}
	for name, command := range want {
		s, ok := have[name]
		if !ok {
			t.Errorf("test.yml: step %q is missing", name)
			continue
		}
		if !strings.Contains(s.Run, command) {
			t.Errorf("test.yml: step %q no longer runs %q", name, command)
		}
		if name != "Build" && !strings.Contains(s.If, "!cancelled()") {
			t.Errorf("test.yml: step %q is skipped after an earlier failure", name)
		}
	}
	// With these set job-wide, `go test ./...` would also run the destructive integration tests, in
	// parallel packages.
	if _, ok := j.Env["SANDTRAP_TEST_POSTGRES"]; ok {
		t.Error("test.yml: SANDTRAP_TEST_POSTGRES is set for the whole job")
	}
	for name, s := range have {
		if _, ok := s.Env["SANDTRAP_TEST_POSTGRES"]; ok && name != "Run PostgreSQL integration tests" {
			t.Errorf("test.yml: step %q sees the test database", name)
		}
	}
}

func TestWebCIRunsLintBuildAndTestInOneJob(t *testing.T) {
	w := loadWorkflow(t, "web-ci.yml")
	j := w.Jobs["web"]
	if w.Jobs == nil || len(w.Jobs) != 1 || j.With["enable-lint"] != false || j.With["enable-build"] != false {
		t.Fatalf("web-ci.yml: want one job with the separate lint and build jobs off, got %v", j.With)
	}
	command, _ := j.With["test-command"].(string)
	for _, c := range []string{"npm run lint", "npm run build", "npm test"} {
		if !strings.Contains(command, c) {
			t.Errorf("web-ci.yml: test-command no longer runs %q:\n%s", c, command)
		}
	}
}
