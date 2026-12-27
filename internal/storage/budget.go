package storage

import (
	"context"
	"errors"
	"sync/atomic"
)

// ErrReadTooLarge marks a request stopped because its reads used up its
// ReadBudget. The same request would fail again.
var ErrReadTooLarge = errors.New("storage: the request reads too much stored data")

// MaxReadBytes is how much stored data one request may read into memory. The
// rows carry every raw measurement, and neither the archive nor a submission
// limits how many a series or run gathers.
const MaxReadBytes = 512 << 20

// ReadBudget is the memory that a request's archive reads may still fill. The
// store spends it on every row as it scans them, so all of a request's reads
// share one limit. It never refunds a row the caller has dropped.
type ReadBudget struct{ left atomic.Int64 }

type readBudgetKey struct{}

// WithReadBudget gives the reads made with the returned context limit bytes to
// share, instead of any budget ctx already has.
func WithReadBudget(ctx context.Context, limit int) context.Context {
	budget := &ReadBudget{}
	budget.left.Store(int64(limit))
	return context.WithValue(ctx, readBudgetKey{}, budget)
}

// EnsureReadBudget gives ctx a budget of limit bytes unless it already has one,
// such as the budget of the HTTP request being served.
func EnsureReadBudget(ctx context.Context, limit int) context.Context {
	if ReadBudgetFrom(ctx) != nil {
		return ctx
	}
	return WithReadBudget(ctx, limit)
}

// ReadBudgetFrom returns the budget of ctx, or nil when its reads have no limit.
func ReadBudgetFrom(ctx context.Context) *ReadBudget {
	budget, _ := ctx.Value(readBudgetKey{}).(*ReadBudget)
	return budget
}

// Spend takes size bytes, and returns ErrReadTooLarge once the budget is used
// up. A nil budget has no limit.
func (b *ReadBudget) Spend(size int) error {
	if b != nil && b.left.Add(-int64(size)) < 0 {
		return ErrReadTooLarge
	}
	return nil
}
