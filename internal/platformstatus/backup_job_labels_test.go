package platformstatus_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The backup freshness probe lists Jobs by app.kubernetes.io/name=sandtrap-postgresql-backup.
// CronJob pod-template labels alone are not enough; Job objects need jobTemplate.metadata.labels.
func TestBackupCronJobLabelsJobsForFreshnessProbe(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "deploy", "postgres", "backup.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	jobTemplate := strings.Index(text, "jobTemplate:")
	if jobTemplate < 0 {
		t.Fatal("jobTemplate missing from backup CronJob")
	}
	podTemplate := strings.Index(text[jobTemplate:], "\n      template:")
	if podTemplate < 0 {
		t.Fatal("pod template missing under jobTemplate")
	}
	jobMeta := text[jobTemplate : jobTemplate+podTemplate]
	label := regexp.MustCompile(`(?m)^\s+app\.kubernetes\.io/name:\s*sandtrap-postgresql-backup\s*$`)
	if !label.MatchString(jobMeta) {
		t.Fatalf("jobTemplate.metadata must label Jobs for kubernetes.postgresql_backup selection; got:\n%s", jobMeta)
	}
}
