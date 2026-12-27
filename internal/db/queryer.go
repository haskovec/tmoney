package db

import (
	"context"
	"database/sql"
)

// Queryer is the query/exec surface shared by *sql.DB and *sql.Tx.
// Repositories run all SQL through a Queryer so the same method works
// inside and outside a transaction.
type Queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
