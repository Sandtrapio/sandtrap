package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Registry is an in-memory finite catalog keyed by resource kind.
type Registry struct {
	entries map[string]Entry
}

// LoadRegistry loads every catalog.json under root/*/catalog.json (and
// root/catalog.json if present). digestOverrides maps kind → sha256 digest and
// fills empty digests for host bring-up without editing the checked-in file.
func LoadRegistry(root string, digestOverrides map[string]string) (Registry, error) {
	reg := Registry{entries: map[string]Entry{}}
	if strings.TrimSpace(root) == "" {
		return reg, fmt.Errorf("catalog root is required")
	}
	patterns := []string{
		filepath.Join(root, "catalog.json"),
		filepath.Join(root, "*", "catalog.json"),
	}
	var paths []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return Registry{}, err
		}
		paths = append(paths, matches...)
	}
	if len(paths) == 0 {
		return Registry{}, fmt.Errorf("no catalog.json files under %s", root)
	}
	for _, path := range paths {
		entry, err := LoadFile(path)
		if err != nil {
			return Registry{}, fmt.Errorf("%s: %w", path, err)
		}
		if override := strings.TrimSpace(digestOverrides[entry.Kind]); override != "" {
			entry.Image.Digest = override
			if err := entry.Validate(); err != nil {
				return Registry{}, fmt.Errorf("%s digest override: %w", entry.Kind, err)
			}
		}
		if _, exists := reg.entries[entry.Kind]; exists {
			return Registry{}, fmt.Errorf("duplicate catalog kind %q", entry.Kind)
		}
		reg.entries[entry.Kind] = entry
	}
	return reg, nil
}

// Entry returns one catalog kind or an error when unknown.
func (r Registry) Entry(kind string) (Entry, error) {
	entry, ok := r.entries[strings.TrimSpace(kind)]
	if !ok {
		return Entry{}, fmt.Errorf("unknown catalog kind %q", kind)
	}
	return entry, nil
}

// DigestOverridesFromEnv reads SANDTRAP_CATALOG_DIGEST_<KIND> values.
// Example: SANDTRAP_CATALOG_DIGEST_http_api_fixture=sha256:…
func DigestOverridesFromEnv() map[string]string {
	overrides := map[string]string{}
	const prefix = "SANDTRAP_CATALOG_DIGEST_"
	for _, env := range os.Environ() {
		key, value, ok := strings.Cut(env, "=")
		if !ok || !strings.HasPrefix(key, prefix) {
			continue
		}
		kind := strings.TrimPrefix(key, prefix)
		if kind == "" || strings.TrimSpace(value) == "" {
			continue
		}
		overrides[kind] = strings.TrimSpace(value)
	}
	return overrides
}
