// Package validate holds shared CLI argument checks for maintainer ops.
package validate

import (
	"fmt"
	"regexp"
)

var (
	namespaceRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	imageRE     = regexp.MustCompile(`^[A-Za-z0-9./:@_-]+$`)
	timeoutRE   = regexp.MustCompile(`^[1-9][0-9]*[smh]$`)
	runnerIDRE  = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	migrationRE = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)
)

func Namespace(v string) error {
	if !namespaceRE.MatchString(v) {
		return fmt.Errorf("invalid namespace")
	}
	return nil
}

func Image(v string) error {
	if !imageRE.MatchString(v) {
		return fmt.Errorf("invalid image reference")
	}
	return nil
}

func Timeout(v string) error {
	if !timeoutRE.MatchString(v) {
		return fmt.Errorf("invalid timeout")
	}
	return nil
}

func RunnerID(v string) error {
	if !runnerIDRE.MatchString(v) {
		return fmt.Errorf("--runner-id must be a sha256 image identifier")
	}
	return nil
}

func MigrationFilename(v string) error {
	if !migrationRE.MatchString(v) {
		return fmt.Errorf("invalid migration filename: %s", v)
	}
	return nil
}
