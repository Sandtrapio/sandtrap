package migration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresIntegration(t *testing.T) {
	connectionString := os.Getenv("SANDTRAP_TEST_POSTGRES")
	if connectionString == "" {
		t.Skip("SANDTRAP_TEST_POSTGRES is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	connectionConfig, err := pgx.ParseConfig(connectionString)
	if err != nil {
		t.Fatal(err)
	}
	migrationDirectory := filepath.Join("..", "..", "migrations")
	migrations, err := load(migrationDirectory)
	if err != nil {
		t.Fatal(err)
	}

	if err := Run(ctx, connectionConfig.Copy(), Config{Directory: migrationDirectory, LockTimeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, connectionConfig.Copy(), Config{Directory: migrationDirectory, LockTimeout: time.Second}); err != nil {
		t.Fatalf("idempotent rerun failed: %v", err)
	}

	conn, err := pgx.ConnectConfig(ctx, connectionConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var ledgerCount int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&ledgerCount); err != nil || ledgerCount != len(migrations) {
		t.Fatalf("unexpected ledger count %d: %v", ledgerCount, err)
	}

	if _, err := conn.Exec(ctx, `UPDATE schema_migrations SET checksum=repeat('0', 64) WHERE id=$1`, migrations[0].ID); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, connectionConfig.Copy(), Config{Directory: migrationDirectory, LockTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE id=$2`, migrations[0].Checksum, migrations[0].ID); err != nil {
		t.Fatal(err)
	}

	lockConn, err := pgx.ConnectConfig(ctx, connectionConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockConn.Close(context.Background()) }()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, connectionConfig.Copy(), Config{Directory: migrationDirectory, LockTimeout: 100 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "lock timed out") {
		t.Fatalf("expected lock timeout, got %v", err)
	}
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, advisoryLockKey); err != nil {
		t.Fatal(err)
	}

	failingDirectory := t.TempDir()
	for _, migration := range migrations {
		if err := os.WriteFile(filepath.Join(failingDirectory, migration.Name), []byte(migration.SQL), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(failingDirectory, "9999_atomic_failure.sql"), []byte(
		"CREATE TABLE atomic_probe (id integer);\nSELECT * FROM table_that_does_not_exist;\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, connectionConfig.Copy(), Config{Directory: failingDirectory, LockTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE") {
		t.Fatalf("expected sanitized database failure, got %v", err)
	}
	var transactionRolledBack bool
	if err := conn.QueryRow(ctx, `
		SELECT to_regclass('public.atomic_probe') IS NULL
		   AND NOT EXISTS (SELECT 1 FROM schema_migrations WHERE id='9999_atomic_failure')`).Scan(&transactionRolledBack); err != nil || !transactionRolledBack {
		t.Fatalf("failed migration was not atomic: %v", err)
	}

	if _, err := conn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, migrations[0].SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE schema_migrations (
			id TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (id) VALUES ($1)`, migrations[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, connectionConfig.Copy(), Config{Directory: migrationDirectory, LockTimeout: time.Second}); err != nil {
		t.Fatalf("legacy ledger adoption failed: %v", err)
	}
	var adopted bool
	if err := conn.QueryRow(ctx, `
		SELECT checksum=$1
		  AND (SELECT is_nullable='NO' FROM information_schema.columns
		       WHERE table_schema='public' AND table_name='schema_migrations' AND column_name='checksum')
		FROM schema_migrations WHERE id=$2`, migrations[0].Checksum, migrations[0].ID).Scan(&adopted); err != nil || !adopted {
		t.Fatalf("legacy checksum was not adopted: %v", err)
	}
}
