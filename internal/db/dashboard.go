package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"go.kenn.io/benchdb/internal/storage"
)

// ListDashboards returns every stored dashboard by name.
func (s *Store) ListDashboards(ctx context.Context) ([]storage.Dashboard, error) {
	rows, err := s.q.ListDashboards(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]storage.Dashboard, len(rows))
	for i, row := range rows {
		out[i] = dashboardFromRow(row)
	}
	return out, nil
}

// GetDashboard returns one dashboard, or storage.ErrNotFound.
func (s *Store) GetDashboard(ctx context.Context, name string) (storage.Dashboard, error) {
	row, err := s.q.GetDashboard(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.Dashboard{}, storage.ErrNotFound
	}
	return dashboardFromRow(row), err
}

// PutDashboard creates or replaces the dashboard with this name.
func (s *Store) PutDashboard(ctx context.Context, name string, definition []byte, now time.Time) (storage.Dashboard, error) {
	row, err := s.q.PutDashboard(ctx, PutDashboardParams{Name: name, Definition: definition, UpdatedAt: timestamptz(now)})
	return dashboardFromRow(row), err
}

// DeleteDashboard removes one dashboard, or returns storage.ErrNotFound.
func (s *Store) DeleteDashboard(ctx context.Context, name string) error {
	deleted, err := s.q.DeleteDashboard(ctx, name)
	if err == nil && deleted == 0 {
		err = storage.ErrNotFound
	}
	return err
}

func dashboardFromRow(row Dashboard) storage.Dashboard {
	return storage.Dashboard{Name: row.Name, Definition: row.Definition, UpdatedAt: row.UpdatedAt.Time.UTC()}
}
