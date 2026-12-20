// Command dbidentity fails unless the PostgreSQL server reached through SANDTRAP_TEST_POSTGRES is
// the instance named by SANDTRAP_TEST_POSTGRES_INSTANCE (its pg_control_system() identifier, unique
// to each initialised cluster). test-local.sh runs it before the destructive integration tests.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

func main() {
	if err := check(os.Getenv("SANDTRAP_TEST_POSTGRES"), os.Getenv("SANDTRAP_TEST_POSTGRES_INSTANCE")); err != nil {
		fmt.Fprintln(os.Stderr, "dbidentity:", err)
		os.Exit(1)
	}
}

func check(url, want string) error {
	if url == "" || want == "" {
		return errors.New("SANDTRAP_TEST_POSTGRES and SANDTRAP_TEST_POSTGRES_INSTANCE are both required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err // pgx leaves the password out
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var got string
	if err := conn.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&got); err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the server at the published port is instance %s, not the new container's %s", got, want)
	}
	return nil
}
