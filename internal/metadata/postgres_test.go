package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeDatabase struct {
	exec     func(context.Context, string, ...any) (pgconn.CommandTag, error)
	query    func(context.Context, string, ...any) (rows, error)
	queryRow func(context.Context, string, ...any) row
}

func (f fakeDatabase) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return f.exec(ctx, sql, args...)
}

func (f fakeDatabase) Query(ctx context.Context, sql string, args ...any) (rows, error) {
	return f.query(ctx, sql, args...)
}

func (f fakeDatabase) QueryRow(ctx context.Context, sql string, args ...any) row {
	return f.queryRow(ctx, sql, args...)
}

type fakeRow struct {
	values []any
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return assign(dest, r.values)
}

type fakeRows struct {
	values [][]any
	index  int
	err    error
}

func (r *fakeRows) Close() {}
func (r *fakeRows) Err() error {
	return r.err
}
func (r *fakeRows) Next() bool {
	return r.index < len(r.values)
}
func (r *fakeRows) Scan(dest ...any) error {
	if r.index >= len(r.values) {
		return errors.New("scan called without a current row")
	}
	err := assign(dest, r.values[r.index])
	r.index++
	return err
}

func assign(dest, values []any) error {
	if len(dest) != len(values) {
		return errors.New("scan destination count mismatch")
	}
	for i := range dest {
		target := reflect.ValueOf(dest[i])
		if target.Kind() != reflect.Pointer || target.IsNil() {
			return errors.New("scan destination is not a pointer")
		}
		value := reflect.ValueOf(values[i])
		if !value.IsValid() {
			target.Elem().Set(reflect.Zero(target.Elem().Type()))
			continue
		}
		if value.Type().AssignableTo(target.Elem().Type()) {
			target.Elem().Set(value)
			continue
		}
		if value.Type().ConvertibleTo(target.Elem().Type()) {
			target.Elem().Set(value.Convert(target.Elem().Type()))
			continue
		}
		return errors.New("scan value type mismatch")
	}
	return nil
}

func TestSandboxReturnsNotFound(t *testing.T) {
	store := newStore(fakeDatabase{
		queryRow: func(context.Context, string, ...any) row {
			return fakeRow{err: pgx.ErrNoRows}
		},
	})

	_, err := store.Sandbox(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Sandbox() error = %v, want ErrNotFound", err)
	}
}

func TestCreateOperationReportsIdempotencyConflict(t *testing.T) {
	rowsAffected := int64(1)
	store := newStore(fakeDatabase{
		exec: func(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if !strings.Contains(sql, "ON CONFLICT (idempotency_key) DO NOTHING") {
				t.Fatalf("CreateOperation() did not enforce idempotency: %s", sql)
			}
			return pgconn.NewCommandTag(commandTag(rowsAffected)), nil
		},
	})
	operation := Operation{ID: "7cd3df92-c30b-445d-983f-0ec54b6ab382", SandboxID: "sandbox-1", Type: "create", IdempotencyKey: "create:request-1", State: "pending"}

	created, err := store.CreateOperation(context.Background(), operation)
	if err != nil || !created {
		t.Fatalf("first CreateOperation() = (%v, %v), want (true, nil)", created, err)
	}
	rowsAffected = 0
	created, err = store.CreateOperation(context.Background(), operation)
	if err != nil || created {
		t.Fatalf("duplicate CreateOperation() = (%v, %v), want (false, nil)", created, err)
	}
}

func TestResourcesBySandboxScansJSONMetadata(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	store := newStore(fakeDatabase{
		query: func(_ context.Context, sql string, args ...any) (rows, error) {
			if args[0] != "sandbox-1" {
				t.Fatalf("ResourcesBySandbox() sandbox argument = %v", args[0])
			}
			return &fakeRows{values: [][]any{{"resource-1", "sandbox-1", "http_fixture", "running", json.RawMessage(`{"port":8080}`), json.RawMessage(`{"ready":true}`), now, (*time.Time)(nil)}}}, nil
		},
	})

	resources, err := store.ResourcesBySandbox(context.Background(), "sandbox-1")
	if err != nil {
		t.Fatalf("ResourcesBySandbox() error = %v", err)
	}
	if len(resources) != 1 || resources[0].Kind != "http_fixture" || string(resources[0].Spec) != `{"port":8080}` {
		t.Fatalf("ResourcesBySandbox() = %#v", resources)
	}
}

func TestClaimExpiryIsAtomicAndIdempotent(t *testing.T) {
	store := newStore(fakeDatabase{
		queryRow: func(_ context.Context, sql string, args ...any) row {
			if !strings.Contains(sql, "WITH claimed AS") || !strings.Contains(sql, "SET lifecycle_state = 'tearing_down'") {
				t.Fatalf("ClaimExpiry() is not one atomic statement: %s", sql)
			}
			if args[1] != "sandbox-1" || args[2] != "expire:sandbox-1" {
				t.Fatalf("ClaimExpiry() args = %#v", args)
			}
			if id, ok := args[0].(string); !ok || len(id) != 36 {
				t.Fatalf("ClaimExpiry() operation ID = %#v", args[0])
			}
			return fakeRow{values: []any{true}}
		},
	})

	claimed, err := store.ClaimExpiry(context.Background(), "sandbox-1")
	if err != nil || !claimed {
		t.Fatalf("ClaimExpiry() = (%v, %v), want (true, nil)", claimed, err)
	}
}

func TestClaimDestroyAtomicallyTransitionsSandbox(t *testing.T) {
	store := newStore(fakeDatabase{
		queryRow: func(_ context.Context, sql string, args ...any) row {
			if !strings.Contains(sql, "operation_type, idempotency_key") || !strings.Contains(sql, "lifecycle_state = 'tearing_down'") {
				t.Fatalf("ClaimDestroy() is not atomic: %s", sql)
			}
			want := []any{"sbx-1", "owner-1", "operation-1", "destroy:request-1"}
			if !reflect.DeepEqual(args, want) {
				t.Fatalf("ClaimDestroy() args = %#v, want %#v", args, want)
			}
			return fakeRow{values: []any{true}}
		},
	})

	claimed, err := store.ClaimDestroy(context.Background(), "sbx-1", "owner-1", "operation-1", "destroy:request-1")
	if err != nil || !claimed {
		t.Fatalf("ClaimDestroy() = (%v, %v)", claimed, err)
	}
}

func TestCompleteLifecycleOperationUpdatesStateOperationAndEvent(t *testing.T) {
	store := newStore(fakeDatabase{
		exec: func(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			for _, fragment := range []string{"UPDATE sandboxes", "UPDATE lifecycle_operations", "INSERT INTO lifecycle_events"} {
				if !strings.Contains(sql, fragment) {
					t.Fatalf("CompleteLifecycleOperation() omitted %q: %s", fragment, sql)
				}
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		},
	})

	err := store.CompleteLifecycleOperation(context.Background(), "sbx-1", "create:request-1", "running", "sandbox_created", "owner-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
}

func TestExpiredSandboxesPreservesAuthoritativeNamespace(t *testing.T) {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	store := newStore(fakeDatabase{
		query: func(_ context.Context, sql string, args ...any) (rows, error) {
			if !strings.Contains(sql, "SELECT id, owner_id, namespace") {
				t.Fatalf("ExpiredSandboxes() did not select namespace: %s", sql)
			}
			return &fakeRows{values: [][]any{{"sbx-1", "owner-1", "sandbox-custom", "idle", now.Add(-time.Hour), now.Add(-time.Minute)}}}, nil
		},
	})

	sandboxes, err := store.ExpiredSandboxes(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(sandboxes) != 1 || sandboxes[0].Namespace != "sandbox-custom" {
		t.Fatalf("ExpiredSandboxes() = %#v", sandboxes)
	}
}

func TestClaimExpiryReturnsFalseWhenAlreadyClaimed(t *testing.T) {
	store := newStore(fakeDatabase{
		queryRow: func(context.Context, string, ...any) row {
			return fakeRow{err: pgx.ErrNoRows}
		},
	})

	claimed, err := store.ClaimExpiry(context.Background(), "sandbox-1")
	if err != nil || claimed {
		t.Fatalf("ClaimExpiry() = (%v, %v), want (false, nil)", claimed, err)
	}
}

func TestMarkTornDownRequiresClaimedSandbox(t *testing.T) {
	store := newStore(fakeDatabase{
		exec: func(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if !strings.Contains(sql, "lifecycle_state = 'torn_down'") || !strings.Contains(sql, "sandbox_torn_down") {
				t.Fatalf("MarkTornDown() omitted state or event update: %s", sql)
			}
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		},
	})

	err := store.MarkTornDown(context.Background(), "sandbox-1", time.Now())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("MarkTornDown() error = %v, want ErrNotFound", err)
	}
}

func commandTag(rows int64) string {
	if rows == 0 {
		return "INSERT 0 0"
	}
	return "INSERT 0 1"
}
