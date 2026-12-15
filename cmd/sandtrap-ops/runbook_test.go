package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const maintainerRunbook = "../../docs/operations/Maintainer Runbook — Control Plane and Telemetry.md"

var fenceRE = regexp.MustCompile("^([ \t]*)```(.*)$")

type shellBlock struct {
	line int
	text string
}

// shellBlocks returns the runbook's fenced shell examples without their list
// indentation.
func shellBlocks(t *testing.T) []shellBlock {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(maintainerRunbook))
	if err != nil {
		t.Fatal(err)
	}
	var blocks []shellBlock
	var open, shell bool
	var indent string
	for i, line := range strings.Split(string(data), "\n") {
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			if !open {
				open, indent = true, m[1]
				shell = m[2] == "bash" || m[2] == "sh" || m[2] == "shell"
				if shell {
					blocks = append(blocks, shellBlock{line: i + 1})
				}
			} else {
				open, shell = false, false
			}
			continue
		}
		if shell {
			blocks[len(blocks)-1].text += strings.TrimPrefix(line, indent) + "\n"
		}
	}
	if open {
		t.Fatal("the runbook has an unclosed code fence")
	}
	return blocks
}

// SB-212 defect 6: every shell example must at least parse.
func TestRunbookShellBlocksParse(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	blocks := shellBlocks(t)
	if len(blocks) == 0 {
		t.Fatal("no shell blocks found")
	}
	for _, block := range blocks {
		cmd := exec.CommandContext(context.Background(), bash, "-n")
		cmd.Stdin = strings.NewReader(block.text)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("runbook line %d does not parse: %v\n%s\n%s", block.line, err, out, block.text)
		}
	}
}

// The collector cutover uses the tested gates.
func TestRunbookUsesTheGateCommands(t *testing.T) {
	var all strings.Builder
	for _, block := range shellBlocks(t) {
		all.WriteString(block.text)
	}
	for _, want := range []string{"sandtrap-ops image verify --tag", "sandtrap-ops collector check-endpoints"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("no runbook shell block runs %q", want)
		}
	}
}
