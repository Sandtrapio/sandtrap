package validate_test

import (
	"strings"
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

func TestDigestAndTag(t *testing.T) {
	good := "sha256:" + strings.Repeat("a", 64)
	for _, v := range []string{good} {
		if err := validate.Digest(v); err != nil {
			t.Errorf("Digest(%q) = %v", v, err)
		}
	}
	for _, v := range []string{"", "sha256:abc", "sha256:" + strings.Repeat("A", 64), good + "0", "md5:" + strings.Repeat("a", 64)} {
		if err := validate.Digest(v); err == nil {
			t.Errorf("Digest(%q) accepted", v)
		}
	}
	for _, v := range []string{"0.1.1", "v1_2-3", "latest"} {
		if err := validate.Tag(v); err != nil {
			t.Errorf("Tag(%q) = %v", v, err)
		}
	}
	for _, v := range []string{"", "-bad", ".bad", "a b", "../x", strings.Repeat("a", 129)} {
		if err := validate.Tag(v); err == nil {
			t.Errorf("Tag(%q) accepted", v)
		}
	}
}
