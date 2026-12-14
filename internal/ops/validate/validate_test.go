package validate_test

import (
	"testing"

	"github.com/sandtrap/platform/internal/ops/validate"
)

func TestValidators(t *testing.T) {
	cases := []struct {
		name string
		fn   func(string) error
		ok   string
		bad  string
	}{
		{"namespace", validate.Namespace, "sandtrap-system", "Sandtrap"},
		{"image", validate.Image, "sandtrap-controller:0.1.0", "bad image"},
		{"timeout", validate.Timeout, "10m", "0m"},
		{"runner", validate.RunnerID, "sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "sha256:abc"},
		{"migration", validate.MigrationFilename, "0001_platform_metadata.sql", "bad.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.fn(tc.ok); err != nil {
				t.Fatalf("ok: %v", err)
			}
			if err := tc.fn(tc.bad); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
