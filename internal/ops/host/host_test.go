package host_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/host"
	"github.com/sandtrap/platform/internal/ops/opexec"
)

type memFS struct {
	files    map[string][]byte
	dirs     map[string]bool
	look     map[string]string
	readErr  map[string]error
	writeErr error
	mkdirErr error
}

func (m *memFS) ReadFile(name string) ([]byte, error) {
	if err := m.readErr[name]; err != nil {
		return nil, err
	}
	b, ok := m.files[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), b...), nil
}
func (m *memFS) WriteFile(name string, data []byte, _ os.FileMode) error {
	if m.writeErr != nil {
		return m.writeErr
	}
	if m.files == nil {
		m.files = map[string][]byte{}
	}
	m.files[name] = append([]byte(nil), data...)
	return nil
}
func (m *memFS) MkdirAll(path string, _ os.FileMode) error {
	if m.mkdirErr != nil {
		return m.mkdirErr
	}
	if m.dirs == nil {
		m.dirs = map[string]bool{}
	}
	m.dirs[path] = true
	return nil
}
func (m *memFS) LookPath(file string) (string, error) {
	if m.look != nil {
		if p, ok := m.look[file]; ok {
			if p == "" {
				return "", os.ErrNotExist
			}
			return p, nil
		}
	}
	return "/bin/" + file, nil
}

type staticFacts struct {
	f   host.HostFacts
	err error
}

func (s staticFacts) Read(context.Context, string) (host.HostFacts, error) { return s.f, s.err }

func TestPreflightPasses(t *testing.T) {
	facts := host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     8,
		MemTotal:  16 * 1024 * 1024,
		DiskFree:  300 * 1024 * 1024,
		HasCurl:   true,
	}
	if err := host.Preflight(facts, host.PreflightOptions{Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

func TestPreflightRejectsMemory(t *testing.T) {
	facts := host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     8,
		MemTotal:  10 * 1024 * 1024,
		DiskFree:  300 * 1024 * 1024,
		HasCurl:   true,
	}
	if err := host.Preflight(facts, host.PreflightOptions{Stdout: io.Discard, Stderr: io.Discard}); err == nil {
		t.Fatal("expected memory failure")
	}
}

func TestPreflightAllows15GiBUsable(t *testing.T) {
	facts := host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     4,
		MemTotal:  15 * 1024 * 1024, // exactly the 1 GiB allowance floor
		DiskFree:  250 * 1024 * 1024,
		HasCurl:   true,
	}
	if err := host.Preflight(facts, host.PreflightOptions{Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

func TestWSLDropInContent(t *testing.T) {
	if !strings.Contains(host.WSLDropIn, "ExecStartPre=-/bin/umount -l /Docker/host") {
		t.Fatal("drop-in missing umount")
	}
}

func TestEnsureWSLDockerMountCompat(t *testing.T) {
	r := &opexec.FakeRunner{Look: map[string]string{"systemctl": "/bin/systemctl", "umount": "/bin/umount", "findmnt": "/bin/findmnt"}}
	fs := &memFS{files: map[string][]byte{}}
	if err := host.EnsureWSLDockerMountCompat(context.Background(), r, fs, 0, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	got := string(fs.files["/etc/systemd/system/k3s.service.d/hide-docker-desktop-mount.conf"])
	if got != host.WSLDropIn {
		t.Fatalf("drop-in mismatch")
	}
}

func TestEnsureWSLRequiresRoot(t *testing.T) {
	err := host.EnsureWSLDockerMountCompat(context.Background(), &opexec.FakeRunner{}, &memFS{}, 1000, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("expected root error")
	}
}

func TestNeedsWSLMountFix(t *testing.T) {
	r := &opexec.FakeRunner{RunResults: map[string]error{"findmnt /Docker/host": os.ErrNotExist}}
	if !host.NeedsWSLMountFix(context.Background(), r, "a b c d e f g\n") {
		t.Fatal("expected true for 7-field mounts")
	}
	if host.NeedsWSLMountFix(context.Background(), r, "a b c d e f\n") {
		t.Fatal("expected false")
	}
}

func TestInstallK3s(t *testing.T) {
	r := &opexec.FakeRunner{
		Look: map[string]string{"sh": "/bin/sh", "groupadd": "/bin/groupadd", "usermod": "/bin/usermod", "findmnt": "/bin/findmnt"},
		RunResults: map[string]error{
			"findmnt /Docker/host": os.ErrNotExist,
		},
	}
	fs := &memFS{files: map[string][]byte{"/proc/mounts": []byte("a b c d e f\n")}}
	facts := staticFacts{f: host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     8,
		MemTotal:  16 * 1024 * 1024,
		DiskFree:  300 * 1024 * 1024,
		HasCurl:   true,
	}}
	err := host.InstallK3s(context.Background(), host.InstallK3sOptions{
		Runner:      r,
		FS:          fs,
		Facts:       facts,
		EUID:        0,
		CurrentUser: "ubuntu",
		Stdout:      io.Discard,
		Stderr:      io.Discard,
		Installer:   strings.NewReader("#!/bin/sh\n"),
		Mounts:      "a b c d e f\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Commands) < 2 {
		t.Fatalf("expected install commands, got %#v", r.Commands)
	}
}

func TestOSFSUsesOperatingSystemAndRunner(t *testing.T) {
	runner := &opexec.FakeRunner{Look: map[string]string{"tool": "/bin/tool"}}
	fs := host.OSFS{Runner: runner}
	directory := filepath.Join(t.TempDir(), "nested")
	if err := fs.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "value")
	if err := fs.WriteFile(file, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	content, err := fs.ReadFile(file)
	if err != nil || string(content) != "content" {
		t.Fatalf("ReadFile() = %q, %v", content, err)
	}
	if path, err := fs.LookPath("tool"); err != nil || path != "/bin/tool" {
		t.Fatalf("LookPath() = %q, %v", path, err)
	}
}

func TestSystemFactReaderReadsHostFacts(t *testing.T) {
	fs := &memFS{
		files: map[string][]byte{
			"/etc/os-release": []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n# ignored\nMALFORMED\n"),
			"/proc/meminfo":   []byte("MemTotal:       16777216 kB\n"),
		},
	}
	runner := &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
		"nproc":        {Data: []byte("8\n")},
		"df -Pk /data": {Data: []byte("Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/root 1 1 314572800 1% /data\n")},
	}}
	facts, err := (host.SystemFactReader{FS: fs, Runner: runner}).Read(context.Background(), "/data")
	if err != nil {
		t.Fatal(err)
	}
	if facts.OSRelease["ID"] != "ubuntu" || facts.OSRelease["VERSION_ID"] != "24.04" {
		t.Fatalf("OSRelease = %#v", facts.OSRelease)
	}
	if facts.Nproc != 8 || facts.MemTotal != 16777216 || facts.DiskFree != 314572800 || !facts.HasCurl {
		t.Fatalf("facts = %#v", facts)
	}
	if !fs.dirs["/data"] {
		t.Fatal("data directory was not created")
	}
}

func TestSystemFactReaderReportsInvalidHostInputs(t *testing.T) {
	validFiles := map[string][]byte{
		"/etc/os-release": []byte("ID=ubuntu\nVERSION_ID=24.04\n"),
		"/proc/meminfo":   []byte("MemTotal: 16777216 kB\n"),
	}
	validOutputs := map[string]opexec.OutputResult{
		"nproc":        {Data: []byte("8\n")},
		"df -Pk /data": {Data: []byte("header\n/dev/root 1 1 314572800\n")},
	}
	tests := []struct {
		name   string
		fs     *memFS
		runner *opexec.FakeRunner
	}{
		{name: "missing os release", fs: &memFS{files: map[string][]byte{}}, runner: &opexec.FakeRunner{}},
		{
			name: "nproc command",
			fs:   &memFS{files: validFiles},
			runner: &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				"nproc": {Err: errors.New("failed")},
			}},
		},
		{
			name: "invalid nproc",
			fs:   &memFS{files: validFiles},
			runner: &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				"nproc": {Data: []byte("many")},
			}},
		},
		{
			name: "invalid memory",
			fs: &memFS{files: map[string][]byte{
				"/etc/os-release": []byte("ID=ubuntu\n"),
				"/proc/meminfo":   []byte("MemFree: 1 kB\n"),
			}},
			runner: &opexec.FakeRunner{Outputs: validOutputs},
		},
		{
			name:   "mkdir",
			fs:     &memFS{files: validFiles, mkdirErr: errors.New("read-only")},
			runner: &opexec.FakeRunner{Outputs: validOutputs},
		},
		{
			name: "df output",
			fs:   &memFS{files: validFiles},
			runner: &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				"nproc":        {Data: []byte("8")},
				"df -Pk /data": {Data: []byte("header only")},
			}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := (host.SystemFactReader{FS: test.fs, Runner: test.runner}).Read(context.Background(), "/data"); err == nil {
				t.Fatal("Read() succeeded")
			}
		})
	}
}

func TestPreflightRejectsEachUnsupportedHostCondition(t *testing.T) {
	valid := host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     8, MemTotal: 16 * 1024 * 1024, DiskFree: 300 * 1024 * 1024, HasCurl: true,
	}
	tests := []struct {
		name  string
		alter func(*host.HostFacts)
	}{
		{name: "operating system", alter: func(f *host.HostFacts) { f.OSRelease["ID"] = "debian" }},
		{name: "cpu", alter: func(f *host.HostFacts) { f.Nproc = 3 }},
		{name: "disk", alter: func(f *host.HostFacts) { f.DiskFree = 1; f.DataPath = "/data" }},
		{name: "curl", alter: func(f *host.HostFacts) { f.HasCurl = false }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			facts := valid
			facts.OSRelease = map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"}
			test.alter(&facts)
			if err := host.Preflight(facts, host.PreflightOptions{}); err == nil {
				t.Fatal("Preflight() succeeded")
			}
		})
	}
}

func TestDataPathUsesEnvironmentOrDefault(t *testing.T) {
	t.Setenv("SANDTRAP_DATA_PATH", "/custom")
	if got := host.DataPath(); got != "/custom" {
		t.Fatalf("DataPath() = %q", got)
	}
	t.Setenv("SANDTRAP_DATA_PATH", "")
	if got := host.DataPath(); got != "/var/lib/rancher/k3s/storage" {
		t.Fatalf("DataPath() = %q", got)
	}
}

func TestEnsureWSLDockerMountCompatPropagatesFailures(t *testing.T) {
	tests := []struct {
		name   string
		runner *opexec.FakeRunner
		fs     *memFS
	}{
		{
			name:   "service missing",
			runner: &opexec.FakeRunner{RunResults: map[string]error{"systemctl cat k3s": errors.New("missing")}},
			fs:     &memFS{},
		},
		{name: "mkdir", runner: &opexec.FakeRunner{}, fs: &memFS{mkdirErr: errors.New("mkdir")}},
		{name: "write", runner: &opexec.FakeRunner{}, fs: &memFS{writeErr: errors.New("write")}},
		{
			name:   "daemon reload",
			runner: &opexec.FakeRunner{RunResults: map[string]error{"systemctl daemon-reload": errors.New("reload")}},
			fs:     &memFS{},
		},
		{
			name:   "restart",
			runner: &opexec.FakeRunner{RunResults: map[string]error{"systemctl restart k3s": errors.New("restart")}},
			fs:     &memFS{},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := host.EnsureWSLDockerMountCompat(
				context.Background(), test.runner, test.fs, 0, nil, nil,
			)
			if err == nil {
				t.Fatal("EnsureWSLDockerMountCompat() succeeded")
			}
		})
	}
}

func TestInstallK3sPropagatesSetupFailures(t *testing.T) {
	goodFacts := host.HostFacts{
		OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "24.04"},
		Nproc:     8, MemTotal: 16 * 1024 * 1024, DiskFree: 300 * 1024 * 1024, HasCurl: true,
	}
	tests := []struct {
		name   string
		facts  staticFacts
		runner *opexec.FakeRunner
		opts   host.InstallK3sOptions
	}{
		{
			name: "facts", facts: staticFacts{err: errors.New("facts")},
			runner: &opexec.FakeRunner{},
		},
		{
			name: "groupadd", facts: staticFacts{f: goodFacts},
			runner: &opexec.FakeRunner{RunResults: map[string]error{"groupadd --force --system k3s": errors.New("group")}},
		},
		{
			name: "usermod", facts: staticFacts{f: goodFacts},
			runner: &opexec.FakeRunner{RunResults: map[string]error{"usermod -aG k3s ubuntu": errors.New("user")}},
			opts:   host.InstallK3sOptions{SudoUser: "ubuntu"},
		},
		{
			name: "download", facts: staticFacts{f: goodFacts},
			runner: &opexec.FakeRunner{Outputs: map[string]opexec.OutputResult{
				"curl -sfL https://get.k3s.io": {Err: errors.New("network")},
			}},
		},
		{
			name: "installer", facts: staticFacts{f: goodFacts},
			runner: &opexec.FakeRunner{RunResults: map[string]error{"sh -": errors.New("shell")}},
			opts:   host.InstallK3sOptions{Installer: strings.NewReader("installer")},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opts := test.opts
			opts.Runner = test.runner
			opts.FS = &memFS{}
			opts.Facts = test.facts
			opts.EUID = 0
			opts.Stdout = io.Discard
			opts.Stderr = io.Discard
			opts.Mounts = "a b c d e f\n"
			if err := host.InstallK3s(context.Background(), opts); err == nil {
				t.Fatal("InstallK3s() succeeded")
			}
		})
	}
}
