// Package catalog defines the finite Sandtrap resource-type contract.
// Entries live beside fixture sources; the controller admits only kinds
// recorded here and only when an immutable image digest is present.
package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	kindPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}$`)
)

// Entry is one supported resource type in the finite catalog.
type Entry struct {
	Kind        string    `json:"kind"`
	Version     string    `json:"version"`
	DisplayName string    `json:"display_name"`
	Description string    `json:"description"`
	Image       Image     `json:"image"`
	Manifests   Manifests `json:"manifests"`
	Inputs      []Input   `json:"inputs"`
	Limits      Limits    `json:"limits"`
	Telemetry   Telemetry `json:"telemetry"`
	Lifecycle   Lifecycle `json:"lifecycle"`
	Admission   Admission `json:"admission"`
}

type Image struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	// Digest is the immutable OCI manifest digest (sha256:…). Empty means the
	// entry is not yet ready for controller admission. Prefer the digest from
	// `docker save` index.json / containerd after import—not Docker's local image ID.
	Digest string `json:"digest"`
}

type Manifests struct {
	// Path is relative to the repository root.
	Path string `json:"path"`
}

type Input struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Default     string `json:"default,omitempty"`
	Required    bool   `json:"required"`
}

type Limits struct {
	CPURequest    string `json:"cpu_request"`
	CPULimit      string `json:"cpu_limit"`
	MemoryRequest string `json:"memory_request"`
	MemoryLimit   string `json:"memory_limit"`
	Replicas      int    `json:"replicas"`
}

type Telemetry struct {
	Origin             string   `json:"origin"`
	ResourceAttributes []string `json:"resource_attributes"`
	Spans              []string `json:"spans"`
	Metrics            []string `json:"metrics"`
	Logs               []string `json:"logs"`
}

type Lifecycle struct {
	Provisioner string `json:"provisioner"`
	Teardown    string `json:"teardown"`
	Ownership   string `json:"ownership"`
}

type Admission struct {
	RequireDigest bool `json:"require_digest"`
}

// LoadFile reads and validates a catalog entry JSON file.
func LoadFile(path string) (Entry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, err
	}
	return Parse(raw)
}

// Parse unmarshals and validates a catalog entry document.
func Parse(raw []byte) (Entry, error) {
	var entry Entry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return Entry{}, fmt.Errorf("catalog entry JSON: %w", err)
	}
	if err := entry.Validate(); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

// Validate checks the catalog contract shape. It does not require a digest
// unless Admission.RequireDigest is true and ReadyForAdmission is consulted.
func (e Entry) Validate() error {
	var errs []error
	if !kindPattern.MatchString(e.Kind) {
		errs = append(errs, fmt.Errorf("kind %q is invalid", e.Kind))
	}
	if strings.TrimSpace(e.Version) == "" {
		errs = append(errs, errors.New("version is required"))
	}
	if strings.TrimSpace(e.DisplayName) == "" {
		errs = append(errs, errors.New("display_name is required"))
	}
	if strings.TrimSpace(e.Description) == "" {
		errs = append(errs, errors.New("description is required"))
	}
	if strings.TrimSpace(e.Image.Repository) == "" {
		errs = append(errs, errors.New("image.repository is required"))
	}
	if strings.TrimSpace(e.Image.Tag) == "" {
		errs = append(errs, errors.New("image.tag is required"))
	}
	if e.Image.Digest != "" && !digestPattern.MatchString(e.Image.Digest) {
		errs = append(errs, fmt.Errorf("image.digest %q must be sha256:<64-hex>", e.Image.Digest))
	}
	if strings.TrimSpace(e.Manifests.Path) == "" {
		errs = append(errs, errors.New("manifests.path is required"))
	}
	if e.Limits.Replicas < 1 {
		errs = append(errs, errors.New("limits.replicas must be >= 1"))
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"limits.cpu_request", e.Limits.CPURequest},
		{"limits.cpu_limit", e.Limits.CPULimit},
		{"limits.memory_request", e.Limits.MemoryRequest},
		{"limits.memory_limit", e.Limits.MemoryLimit},
	} {
		if strings.TrimSpace(field.value) == "" {
			errs = append(errs, fmt.Errorf("%s is required", field.name))
		}
	}
	if e.Telemetry.Origin != "sandbox" {
		errs = append(errs, errors.New(`telemetry.origin must be "sandbox"`))
	}
	if len(e.Telemetry.ResourceAttributes) == 0 {
		errs = append(errs, errors.New("telemetry.resource_attributes is required"))
	}
	if len(e.Telemetry.Spans) == 0 || len(e.Telemetry.Metrics) == 0 || len(e.Telemetry.Logs) == 0 {
		errs = append(errs, errors.New("telemetry spans, metrics, and logs are required"))
	}
	if strings.TrimSpace(e.Lifecycle.Provisioner) == "" || strings.TrimSpace(e.Lifecycle.Teardown) == "" || strings.TrimSpace(e.Lifecycle.Ownership) == "" {
		errs = append(errs, errors.New("lifecycle.provisioner, teardown, and ownership are required"))
	}
	if !e.Admission.RequireDigest {
		errs = append(errs, errors.New("admission.require_digest must be true"))
	}
	return errors.Join(errs...)
}

// ReadyForAdmission reports whether the entry has an immutable digest and
// can be deployed by the controller.
func (e Entry) ReadyForAdmission() bool {
	return e.Admission.RequireDigest && digestPattern.MatchString(e.Image.Digest)
}

// AdmittedImageRef returns repository@digest for controller apply.
func (e Entry) AdmittedImageRef() (string, error) {
	if !e.ReadyForAdmission() {
		return "", errors.New("catalog entry is not ready for admission: image digest required")
	}
	return e.Image.Repository + "@" + e.Image.Digest, nil
}

// LocalDevImageRef returns repository:tag for maintainer docker build/import.
func (e Entry) LocalDevImageRef() string {
	return e.Image.Repository + ":" + e.Image.Tag
}
