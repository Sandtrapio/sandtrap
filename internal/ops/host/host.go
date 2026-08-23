// Package host implements Ubuntu host preflight and K3s install helpers.
package host

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

const (
	requiredCPU           = 4
	requiredMemGiB        = 16
	reservedMemAllowance  = 1 * 1024 * 1024 // KiB
	requiredMemKiB        = requiredMemGiB*1024*1024 - reservedMemAllowance
	requiredDiskKiB       = 250 * 1024 * 1024
	defaultDataPath       = "/var/lib/rancher/k3s/storage"
	wslDropInDir          = "/etc/systemd/system/k3s.service.d"
	wslDropInPath         = wslDropInDir + "/hide-docker-desktop-mount.conf"
	k3sInstallURL         = "https://get.k3s.io"
	k3sInstallExec        = "server --write-kubeconfig-mode 640 --write-kubeconfig-group k3s --disable traefik"
)

// WSLDropIn is the systemd drop-in that hides Docker Desktop's /Docker/host mount.
const WSLDropIn = `[Service]
# Docker Desktop WSL integration publishes /Docker/host with mount options
# containing an unescaped space (path=C:\Program Files\...). kubelet's
# mount-utils parser requires exactly 6 whitespace-separated /proc/mounts
# fields and aborts with:
#   system validation failed - wrong number of fields (expected 6, got 7)
# Lazy-unmount before start so that line is gone when kubelet validates mounts.
# Failure is ignored when the mount is absent (dedicated hosts, or already cleared).
ExecStartPre=-/bin/umount -l /Docker/host
`

// FS abstracts filesystem reads/writes used by host checks.
type FS interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm os.FileMode) error
	MkdirAll(path string, perm os.FileMode) error
	LookPath(file string) (string, error)
}

// OSFS is the real filesystem + PATH lookup backed by a Runner.
type OSFS struct {
	Runner opexec.Runner
}

func (f OSFS) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }
func (f OSFS) WriteFile(name string, data []byte, perm os.FileMode) error {
	return os.WriteFile(name, data, perm)
}
func (f OSFS) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }
func (f OSFS) LookPath(file string) (string, error)         { return f.Runner.LookPath(file) }

// HostFacts supplies machine measurements for preflight.
type HostFacts struct {
	OSRelease map[string]string
	Nproc     int
	MemTotal  int64 // KiB from /proc/meminfo
	DiskFree  int64 // KiB
	DataPath  string
	HasCurl   bool
}

// FactReader loads HostFacts.
type FactReader interface {
	Read(ctx context.Context, dataPath string) (HostFacts, error)
}

// SystemFactReader reads live host facts.
type SystemFactReader struct {
	FS     FS
	Runner opexec.Runner
}

func (s SystemFactReader) Read(ctx context.Context, dataPath string) (HostFacts, error) {
	raw, err := s.FS.ReadFile("/etc/os-release")
	if err != nil {
		return HostFacts{}, fmt.Errorf("unsupported host: /etc/os-release missing")
	}
	release := parseOSRelease(string(raw))
	nprocOut, err := s.Runner.Output(ctx, "nproc", nil)
	if err != nil {
		return HostFacts{}, fmt.Errorf("nproc: %w", err)
	}
	nproc, err := strconv.Atoi(strings.TrimSpace(string(nprocOut)))
	if err != nil {
		return HostFacts{}, fmt.Errorf("parse nproc: %w", err)
	}
	memInfo, err := s.FS.ReadFile("/proc/meminfo")
	if err != nil {
		return HostFacts{}, err
	}
	memTotal, err := parseMemTotal(string(memInfo))
	if err != nil {
		return HostFacts{}, err
	}
	if err := s.FS.MkdirAll(dataPath, 0o755); err != nil {
		return HostFacts{}, err
	}
	dfOut, err := s.Runner.Output(ctx, "df", []string{"-Pk", dataPath})
	if err != nil {
		return HostFacts{}, fmt.Errorf("df: %w", err)
	}
	diskFree, err := parseDFAvail(string(dfOut))
	if err != nil {
		return HostFacts{}, err
	}
	_, curlErr := s.FS.LookPath("curl")
	return HostFacts{
		OSRelease: release,
		Nproc:     nproc,
		MemTotal:  memTotal,
		DiskFree:  diskFree,
		DataPath:  dataPath,
		HasCurl:   curlErr == nil,
	}, nil
}

// PreflightOptions configures host preflight.
type PreflightOptions struct {
	DataPath string
	Stdout   io.Writer
	Stderr   io.Writer
}

// Preflight validates Ubuntu 24.04 host capacity.
func Preflight(facts HostFacts, opts PreflightOptions) error {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	if facts.OSRelease["ID"] != "ubuntu" || facts.OSRelease["VERSION_ID"] != "24.04" {
		fmt.Fprintln(stderr, "Ubuntu 24.04 is required")
		return fmt.Errorf("ubuntu 24.04 required")
	}
	if facts.Nproc < requiredCPU {
		fmt.Fprintf(stderr, "Need %d vCPU; found %d\n", requiredCPU, facts.Nproc)
		return fmt.Errorf("insufficient cpu")
	}
	memGiB := float64(facts.MemTotal) / 1024 / 1024
	if facts.MemTotal < requiredMemKiB {
		fmt.Fprintf(stderr, "Need %d GiB installed RAM (at least 15.0 GiB usable); found %.1f GiB usable\n", requiredMemGiB, memGiB)
		return fmt.Errorf("insufficient memory")
	}
	if facts.DiskFree < requiredDiskKiB {
		path := facts.DataPath
		if path == "" {
			path = defaultDataPath
		}
		fmt.Fprintf(stderr, "Need 250 GiB free at %s\n", path)
		return fmt.Errorf("insufficient disk")
	}
	if !facts.HasCurl {
		fmt.Fprintln(stderr, "curl is required")
		return fmt.Errorf("curl required")
	}
	fmt.Fprintf(stdout, "Sandtrap host preflight passed: %d vCPU, %.1f GiB usable RAM, %d GiB free.\n",
		facts.Nproc, memGiB, facts.DiskFree/1024/1024)
	return nil
}

// DataPath returns SANDTRAP_DATA_PATH or the default.
func DataPath() string {
	if v := os.Getenv("SANDTRAP_DATA_PATH"); v != "" {
		return v
	}
	return defaultDataPath
}

func parseOSRelease(content string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.Trim(val, `"'`)
		out[key] = val
	}
	return out
}

func parseMemTotal(content string) (int64, error) {
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, fmt.Errorf("invalid MemTotal line")
		}
		return strconv.ParseInt(fields[1], 10, 64)
	}
	return 0, fmt.Errorf("MemTotal not found")
}

func parseDFAvail(content string) (int64, error) {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) < 2 {
		return 0, fmt.Errorf("unexpected df output")
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 4 {
		return 0, fmt.Errorf("unexpected df fields")
	}
	return strconv.ParseInt(fields[3], 10, 64)
}

// EnsureWSLDockerMountCompat installs the k3s systemd drop-in and restarts k3s.
func EnsureWSLDockerMountCompat(ctx context.Context, r opexec.Runner, fs FS, euid int, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if euid != 0 {
		fmt.Fprintf(stderr, "Run as root: sudo sandtrap-ops host ensure-wsl-docker-mount\n")
		return fmt.Errorf("root required")
	}
	if err := r.Run(ctx, opexec.Spec{Name: "systemctl", Args: []string{"cat", "k3s"}, Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		fmt.Fprintln(stderr, "k3s.service is not installed; nothing to patch.")
		return fmt.Errorf("k3s.service missing")
	}
	if err := fs.MkdirAll(wslDropInDir, 0o755); err != nil {
		return err
	}
	if err := fs.WriteFile(wslDropInPath, []byte(WSLDropIn), 0o644); err != nil {
		return err
	}
	_ = r.Run(ctx, opexec.Spec{Name: "findmnt", Args: []string{"/Docker/host"}, Stdout: io.Discard, Stderr: io.Discard})
	// Always attempt lazy unmount; ignore failure when absent.
	_ = r.Run(ctx, opexec.Spec{Name: "umount", Args: []string{"-l", "/Docker/host"}, Stdout: io.Discard, Stderr: io.Discard})
	if err := r.Run(ctx, opexec.Spec{Name: "systemctl", Args: []string{"daemon-reload"}, Stdout: stdout, Stderr: stderr}); err != nil {
		return err
	}
	if err := r.Run(ctx, opexec.Spec{Name: "systemctl", Args: []string{"restart", "k3s"}, Stdout: stdout, Stderr: stderr}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Installed %s and restarted k3s.\n", wslDropInPath)
	fmt.Fprintln(stdout, "Verify: systemctl is-active k3s && KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl get nodes")
	return nil
}

// NeedsWSLMountFix reports whether /Docker/host exists or /proc/mounts has a non-6-field line.
func NeedsWSLMountFix(ctx context.Context, r opexec.Runner, mounts string) bool {
	if err := r.Run(ctx, opexec.Spec{Name: "findmnt", Args: []string{"/Docker/host"}, Stdout: io.Discard, Stderr: io.Discard}); err == nil {
		return true
	}
	sc := bufio.NewScanner(strings.NewReader(mounts))
	for sc.Scan() {
		if len(strings.Fields(sc.Text())) != 6 {
			return true
		}
	}
	return false
}

// InstallK3sOptions configures K3s installation.
type InstallK3sOptions struct {
	Runner     opexec.Runner
	FS         FS
	Facts      FactReader
	EUID       int
	SudoUser   string
	CurrentUser string
	Stdout     io.Writer
	Stderr     io.Writer
	Installer  io.Reader // optional override for get.k3s.io body in tests
	Mounts     string    // optional /proc/mounts content; empty reads live file via FS
}

// InstallK3s runs preflight, installs K3s, and optionally applies the WSL mount fix.
func InstallK3s(ctx context.Context, opts InstallK3sOptions) error {
	stdout, stderr := opts.Stdout, opts.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	dataPath := DataPath()
	facts, err := opts.Facts.Read(ctx, dataPath)
	if err != nil {
		return err
	}
	if err := Preflight(facts, PreflightOptions{DataPath: dataPath, Stdout: stdout, Stderr: stderr}); err != nil {
		return err
	}
	if err := opts.Runner.Run(ctx, opexec.Spec{Name: "groupadd", Args: []string{"--force", "--system", "k3s"}, Stdout: stdout, Stderr: stderr}); err != nil {
		return fmt.Errorf("groupadd k3s: %w", err)
	}
	operator := opts.SudoUser
	if operator == "" && opts.EUID != 0 {
		operator = opts.CurrentUser
	}
	if operator != "" {
		if err := opts.Runner.Run(ctx, opexec.Spec{
			Name: "usermod", Args: []string{"-aG", "k3s", operator}, Stdout: stdout, Stderr: stderr,
		}); err != nil {
			return fmt.Errorf("usermod: %w", err)
		}
	}
	installer := opts.Installer
	if installer == nil {
		out, curlErr := opts.Runner.Output(ctx, "curl", []string{"-sfL", k3sInstallURL})
		if curlErr != nil {
			return fmt.Errorf("download k3s installer: %w", curlErr)
		}
		installer = strings.NewReader(string(out))
	}
	env := opexec.EnvironWith(map[string]string{"INSTALL_K3S_EXEC": k3sInstallExec})
	if err := opts.Runner.Run(ctx, opexec.Spec{
		Name: "sh", Args: []string{"-"}, Env: env, Stdin: installer, Stdout: stdout, Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("install k3s: %w", err)
	}
	mounts := opts.Mounts
	if mounts == "" {
		raw, readErr := opts.FS.ReadFile("/proc/mounts")
		if readErr == nil {
			mounts = string(raw)
		}
	}
	if NeedsWSLMountFix(ctx, opts.Runner, mounts) {
		if err := EnsureWSLDockerMountCompat(ctx, opts.Runner, opts.FS, opts.EUID, stdout, stderr); err != nil {
			return err
		}
	}
	fmt.Fprintln(stdout, "K3s installed. Users in the k3s group can read /etc/rancher/k3s/k3s.yaml.")
	return nil
}
