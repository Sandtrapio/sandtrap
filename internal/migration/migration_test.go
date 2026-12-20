package migration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRequiresDatabaseConfiguration(t *testing.T) {
	err := Run(context.Background(), nil, Config{Directory: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "database configuration is required") {
		t.Fatalf("expected configuration error, got %v", err)
	}
}

func TestLoadSortsAndHashesMigrations(t *testing.T) {
	directory := t.TempDir()
	writeMigration(t, directory, "0002_second.sql", "CREATE TABLE second (id integer);\n")
	writeMigration(t, directory, "0001_first.sql", "CREATE TABLE first (id integer);\n")

	migrations, err := load(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[0].ID != "0001_first" || migrations[1].ID != "0002_second" {
		t.Fatalf("unexpected migration order: %#v", migrations)
	}
	if len(migrations[0].Checksum) != 64 || migrations[0].Checksum == migrations[1].Checksum {
		t.Fatalf("unexpected checksums: %#v", migrations)
	}
}

func TestLoadRejectsInvalidFilename(t *testing.T) {
	directory := t.TempDir()
	writeMigration(t, directory, "first.sql", "SELECT 1;\n")
	_, err := load(directory)
	if err == nil || !strings.Contains(err.Error(), "invalid migration filename") {
		t.Fatalf("expected filename error, got %v", err)
	}
}

func TestLoadRejectsTransactionControl(t *testing.T) {
	for _, statement := range []string{"BEGIN;", "START TRANSACTION;", "COMMIT;", "ROLLBACK;"} {
		t.Run(statement, func(t *testing.T) {
			directory := t.TempDir()
			writeMigration(t, directory, "0001_invalid.sql", statement+"\nSELECT 1;\n")
			_, err := load(directory)
			if err == nil || !strings.Contains(err.Error(), "transaction control") {
				t.Fatalf("expected transaction-control error, got %v", err)
			}
		})
	}
}

func TestLoadRejectsDuplicateSequence(t *testing.T) {
	directory := t.TempDir()
	writeMigration(t, directory, "0001_first.sql", "SELECT 1;\n")
	writeMigration(t, directory, "0001_duplicate.sql", "SELECT 2;\n")
	_, err := load(directory)
	if err == nil || !strings.Contains(err.Error(), "migration sequence 0001") {
		t.Fatalf("expected duplicate-sequence error, got %v", err)
	}
}

func TestLoadRequiresMigration(t *testing.T) {
	_, err := load(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no migration files") {
		t.Fatalf("expected empty-directory error, got %v", err)
	}
}

func writeMigration(t *testing.T, directory, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
