package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	disposableLabel = "com.sandtrap.disposable-test"
	kubeconfig      = "KUBECONFIG=/etc/rancher/k3s/k3s.yaml"
	maxFileSize     = 1 << 20
)

const usage = `sandtrap-check runs bounded local Sandtrap diagnostics.

Usage:
  sandtrap-check docker [--compose] [--container <name-or-id>] [--logs]
  sandtrap-check wsl
  sandtrap-check kubernetes [--events]
  sandtrap-check file <repo-relative-path>
  sandtrap-check cleanup [--force] <container-name-or-id>

The docker, wsl, kubernetes, and file commands are read-only. Cleanup only
removes one container labeled com.sandtrap.disposable-test=true.`

type commandRunner interface {
	Run(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error
	Output(ctx context.Context, name string, args []string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func (execRunner) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type check struct {
	title string
	name  string
	args  []string
}

func main() {
	os.Exit(run(os.Args[1:], execRunner{}, os.Stdout, os.Stderr))
}

func run(args []string, runner commandRunner, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(stdout, usage)
		return 0
	}

	switch args[0] {
	case "docker":
		return runDocker(args[1:], runner, stdout, stderr)
	case "wsl":
		return runWSL(args[1:], runner, stdout, stderr)
	case "kubernetes":
		return runKubernetes(args[1:], runner, stdout, stderr)
	case "file":
		return runFile(args[1:], stdout, stderr)
	case "cleanup":
		return runCleanup(args[1:], runner, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s\n", args[0], usage)
		return 2
	}
}

func runDocker(args []string, runner commandRunner, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("docker", flag.ContinueOnError)
	flags.SetOutput(stderr)
	compose := flags.Bool("compose", false, "include Docker Compose service status")
	container := flags.String("container", "", "inspect one container")
	logs := flags.Bool("logs", false, "include the last 200 container log lines")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "docker does not accept positional arguments")
		return 2
	}
	if *logs && *container == "" {
		fmt.Fprintln(stderr, "docker --logs requires --container")
		return 2
	}

	checks := []check{
		{title: "Docker client and server", name: "docker", args: []string{"version"}},
		{title: "Docker daemon summary", name: "docker", args: []string{"info", "--format", "Server={{.ServerVersion}} Containers={{.Containers}} Running={{.ContainersRunning}} Stopped={{.ContainersStopped}} Images={{.Images}}"}},
		{title: "Container inventory", name: "docker", args: []string{"ps", "--all", "--no-trunc"}},
	}
	if *compose {
		checks = append(checks, check{title: "Compose services", name: "docker", args: []string{"compose", "ps", "--all"}})
	}
	if *container != "" {
		checks = append(checks, check{
			title: "Container inspection",
			name:  "docker",
			args: []string{
				"inspect", "--type", "container", "--format",
				"Name={{.Name}} ID={{.Id}} Image={{.Config.Image}} Status={{.State.Status}} ExitCode={{.State.ExitCode}} Health={{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}",
				"--", *container,
			},
		})
	}
	if *logs {
		checks = append(checks, check{title: "Recent container logs", name: "docker", args: []string{"logs", "--tail", "200", "--", *container}})
	}
	return runChecks(runner, checks, stdout, stderr)
}

func runWSL(args []string, runner commandRunner, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "wsl does not accept arguments")
		return 2
	}
	return runChecks(runner, []check{
		{title: "WSL status", name: "wsl.exe", args: []string{"--status"}},
		{title: "WSL distributions", name: "wsl.exe", args: []string{"--list", "--verbose"}},
		{title: "WSL kernel", name: "wsl.exe", args: []string{"-e", "uname", "-a"}},
	}, stdout, stderr)
}

func runKubernetes(args []string, runner commandRunner, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("kubernetes", flag.ContinueOnError)
	flags.SetOutput(stderr)
	events := flags.Bool("events", false, "include sandtrap-system events")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "kubernetes does not accept positional arguments")
		return 2
	}

	checks := []check{
		{title: "Kubernetes nodes", name: "wsl.exe", args: kubectlArgs("get", "nodes", "-o", "wide")},
		{title: "Sandtrap system workloads", name: "wsl.exe", args: kubectlArgs("-n", "sandtrap-system", "get", "pods,svc", "-o", "wide")},
	}
	if *events {
		checks = append(checks, check{title: "Sandtrap system events", name: "wsl.exe", args: kubectlArgs("-n", "sandtrap-system", "get", "events", "--sort-by=.lastTimestamp")})
	}
	return runChecks(runner, checks, stdout, stderr)
}

func kubectlArgs(args ...string) []string {
	return append([]string{"-e", "env", kubeconfig, "kubectl"}, args...)
}

func runChecks(runner commandRunner, checks []check, stdout, stderr io.Writer) int {
	failures := 0
	for _, current := range checks {
		fmt.Fprintf(stdout, "\n== %s ==\n%s %s\n", current.title, current.name, strings.Join(current.args, " "))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := runner.Run(ctx, current.name, current.args, stdout, stderr)
		cancel()
		if err != nil {
			failures++
			fmt.Fprintf(stderr, "%s failed: %v\n", current.title, err)
		}
	}
	if failures != 0 {
		fmt.Fprintf(stderr, "\n%d check(s) failed.\n", failures)
		return 1
	}
	fmt.Fprintln(stdout, "\nAll checks passed.")
	return 0
}

func runFile(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "file requires exactly one repository-relative path")
		return 2
	}
	content, path, err := readRepoFile(".", args[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "== %s ==\n", path)
	_, _ = stdout.Write(content)
	if len(content) == 0 || content[len(content)-1] != '\n' {
		fmt.Fprintln(stdout)
	}
	return 0
}

func readRepoFile(start, requested string) ([]byte, string, error) {
	if requested == "" || filepath.IsAbs(requested) {
		return nil, "", errors.New("file path must be repository-relative")
	}
	clean := filepath.Clean(requested)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, "", errors.New("file path escapes the repository")
	}

	root, err := findRepoRoot(start)
	if err != nil {
		return nil, "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, "", fmt.Errorf("resolve repository root: %w", err)
	}
	candidate := filepath.Join(root, clean)
	if !pathWithin(root, candidate) {
		return nil, "", errors.New("file path escapes the repository")
	}
	if err := rejectSymlinks(root, clean); err != nil {
		return nil, "", err
	}
	info, err := os.Stat(candidate)
	if err != nil {
		return nil, "", fmt.Errorf("inspect requested file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("requested path is not a regular file")
	}
	if info.Size() > maxFileSize {
		return nil, "", fmt.Errorf("requested file exceeds %d bytes", maxFileSize)
	}
	content, err := os.ReadFile(candidate)
	if err != nil {
		return nil, "", fmt.Errorf("read requested file: %w", err)
	}
	relative, _ := filepath.Rel(root, candidate)
	return content, relative, nil
}

func rejectSymlinks(root, relative string) error {
	current := root
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("inspect repository root: %w", err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("repository root must not be a symlink")
	}
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("inspect requested path: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("requested path must not contain symlinks")
		}
	}
	return nil
}

func findRepoRoot(start string) (string, error) {
	current, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		if info, statErr := os.Stat(filepath.Join(current, "go.mod")); statErr == nil && info.Mode().IsRegular() {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("could not locate repository root")
		}
		current = parent
	}
}

func pathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func runCleanup(args []string, runner commandRunner, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	force := flags.Bool("force", false, "stop a running disposable test container before removal")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 || strings.HasPrefix(flags.Arg(0), "-") {
		fmt.Fprintln(stderr, "cleanup requires exactly one container name or ID")
		return 2
	}
	container := flags.Arg(0)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := runner.Output(ctx, "docker", []string{"inspect", "--type", "container", "--", container})
	if err != nil {
		fmt.Fprintf(stderr, "could not inspect container %q: %s\n", container, strings.TrimSpace(string(data)))
		return 1
	}
	var inspected []struct {
		ID     string `json:"Id"`
		Name   string `json:"Name"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(data, &inspected); err != nil || len(inspected) != 1 || inspected[0].ID == "" {
		fmt.Fprintln(stderr, "docker returned an invalid container inspection result")
		return 1
	}
	if !strings.EqualFold(inspected[0].Config.Labels[disposableLabel], "true") {
		fmt.Fprintf(stderr, "refusing to remove %q: required label %s=true is missing\n", container, disposableLabel)
		return 1
	}

	removeArgs := []string{"rm"}
	if *force {
		removeArgs = append(removeArgs, "--force")
	}
	removeArgs = append(removeArgs, "--", inspected[0].ID)
	if err := runner.Run(ctx, "docker", removeArgs, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "could not remove disposable test container: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Removed disposable test container %s (%s).\n", strings.TrimPrefix(inspected[0].Name, "/"), inspected[0].ID)
	return 0
}
