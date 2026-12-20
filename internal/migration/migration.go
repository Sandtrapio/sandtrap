package migration

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const advisoryLockKey int64 = 6008200932406329712

var (
	migrationNamePattern = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)
	transactionPattern   = regexp.MustCompile(`(?im)^\s*(begin|start\s+transaction|commit|rollback)\s*;`)
)

type file struct {
	ID       string
	Name     string
	Checksum string
	SQL      string
}

// Config controls one bounded migration run.
type Config struct {
	Directory   string
	LockTimeout time.Duration
	Logf        func(string, ...any)
}

func load(directory string) ([]file, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("read migration directory: %w", err)
	}

	var migrations []file
	sequences := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("migration %q must not be a symbolic link", entry.Name())
		}
		if !migrationNamePattern.MatchString(entry.Name()) {
			return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		sequence := entry.Name()[:4]
		if previous, exists := sequences[sequence]; exists {
			return nil, fmt.Errorf("migration sequence %s is used by %q and %q", sequence, previous, entry.Name())
		}
		sequences[sequence] = entry.Name()
		content, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		if transactionPattern.Match(content) {
			return nil, fmt.Errorf("migration %q contains transaction control", entry.Name())
		}
		digest := sha256.Sum256(content)
		migrations = append(migrations, file{
			ID:       strings.TrimSuffix(entry.Name(), ".sql"),
			Name:     entry.Name(),
			Checksum: fmt.Sprintf("%x", digest),
			SQL:      string(content),
		})
	}

	if len(migrations) == 0 {
		return nil, fmt.Errorf("no migration files found")
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Name < migrations[j].Name })
	return migrations, nil
}

// Run verifies and applies the ordered migrations using one PostgreSQL session.
func Run(ctx context.Context, connectionConfig *pgx.ConnConfig, config Config) error {
	if connectionConfig == nil {
		return fmt.Errorf("database configuration is required")
	}
	migrations, err := load(config.Directory)
	if err != nil {
		return err
	}
	if config.LockTimeout <= 0 {
		config.LockTimeout = 60 * time.Second
	}
	if config.Logf == nil {
		config.Logf = func(string, ...any) {}
	}

	connectionConfig = connectionConfig.Copy()
	connectionConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, connectionConfig)
	if err != nil {
		return fmt.Errorf("database connection failed")
	}
	defer func() { _ = conn.Close(context.Background()) }()

	if err := acquireLock(ctx, conn, config.LockTimeout); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, advisoryLockKey) }()

	if err := prepareLedger(ctx, conn, migrations); err != nil {
		return err
	}
	for _, migration := range migrations {
		if err := apply(ctx, conn, migration, config.Logf); err != nil {
			return err
		}
	}
	return nil
}

func acquireLock(ctx context.Context, conn *pgx.Conn, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		var acquired bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, advisoryLockKey).Scan(&acquired); err != nil {
			return databaseError("migration lock", err)
		}
		if acquired {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("migration lock cancelled")
		case <-deadline.C:
			return fmt.Errorf("migration lock timed out after %s", timeout)
		case <-ticker.C:
		}
	}
}

func prepareLedger(ctx context.Context, conn *pgx.Conn, migrations []file) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return databaseError("migration ledger transaction", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var checksumColumnExisted bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND table_name = 'schema_migrations'
			  AND column_name = 'checksum'
		)`).Scan(&checksumColumnExisted)
	if err != nil {
		return databaseError("migration ledger inspection", err)
	}
	_, err = tx.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			id TEXT PRIMARY KEY,
			checksum TEXT,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum TEXT`)
	if err != nil {
		return databaseError("migration ledger initialization", err)
	}

	known := make(map[string]string, len(migrations))
	for _, migration := range migrations {
		known[migration.ID] = migration.Checksum
	}
	rows, err := tx.Query(ctx, `SELECT id, checksum FROM schema_migrations ORDER BY id`)
	if err != nil {
		return databaseError("migration ledger inspection", err)
	}
	type ledgerEntry struct {
		id       string
		checksum *string
	}
	var entries []ledgerEntry
	for rows.Next() {
		var entry ledgerEntry
		if err := rows.Scan(&entry.id, &entry.checksum); err != nil {
			rows.Close()
			return databaseError("migration ledger inspection", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return databaseError("migration ledger inspection", err)
	}
	rows.Close()

	for _, entry := range entries {
		checksum, exists := known[entry.id]
		if !exists {
			return fmt.Errorf("applied migration %s is missing from the bundle", entry.id)
		}
		if entry.checksum == nil {
			if checksumColumnExisted {
				return fmt.Errorf("applied migration %s has no checksum", entry.id)
			}
			if _, err := tx.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE id=$2 AND checksum IS NULL`, checksum, entry.id); err != nil {
				return databaseError("legacy migration checksum adoption", err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE schema_migrations ALTER COLUMN checksum SET NOT NULL`); err != nil {
		return databaseError("migration ledger constraint", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return databaseError("migration ledger commit", err)
	}
	return nil
}

func apply(ctx context.Context, conn *pgx.Conn, migration file, logf func(string, ...any)) error {
	var storedChecksum string
	err := conn.QueryRow(ctx, `SELECT checksum FROM schema_migrations WHERE id=$1`, migration.ID).Scan(&storedChecksum)
	if err == nil {
		if storedChecksum != migration.Checksum {
			return fmt.Errorf("migration checksum mismatch: %s", migration.ID)
		}
		logf("migration %s already applied", migration.ID)
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return databaseError("migration ledger read", err)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return databaseError("migration transaction", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		return databaseError("migration "+migration.ID, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (id, checksum) VALUES ($1, $2)`, migration.ID, migration.Checksum); err != nil {
		return databaseError("migration ledger write", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return databaseError("migration "+migration.ID+" commit", err)
	}
	logf("migration %s applied", migration.ID)
	return nil
}

func databaseError(action string, err error) error {
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return fmt.Errorf("%s failed (SQLSTATE %s)", action, postgresError.Code)
	}
	return fmt.Errorf("%s failed", action)
}
