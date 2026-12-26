package db

import (
	"context"

	"github.com/jackc/pgx/v5"

	"go.kenn.io/benchdb/internal/storage"
)

// meteredDB spends the request's read budget on every row its queries return,
// before the row is decoded. Reads of raw measurements use it, because nothing
// limits how many a submission holds.
type meteredDB struct {
	DBTX
	budget *storage.ReadBudget
}

func (m meteredDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := m.DBTX.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return meteredRows{Rows: rows, budget: m.budget}, nil
}

type meteredRows struct {
	pgx.Rows
	budget *storage.ReadBudget
}

func (r meteredRows) Scan(targets ...any) error {
	size := 0
	for _, value := range r.RawValues() {
		size += len(value)
	}
	if err := r.budget.Spend(size); err != nil {
		return err
	}
	return r.Rows.Scan(targets...)
}
