package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/storage"
)

func TestMapReadErrorWrappedStatementTimeoutIsActionable422(t *testing.T) {
	err := mapReadError(errors.Join(
		errors.New("list series"),
		&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"},
	))

	var statusErr huma.StatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusUnprocessableEntity, statusErr.GetStatus())
	assert.Contains(t, err.Error(), "read query timed out")
}

func TestAReadOverTheBudgetIsTheClientsToFix(t *testing.T) {
	tooLarge := fmt.Errorf("select history: %w", storage.ErrReadTooLarge)

	for _, err := range []error{mapReadError(tooLarge), mapCIReportError(tooLarge)} {
		var statusErr huma.StatusError
		require.ErrorAs(t, err, &statusErr)
		assert.Equal(t, http.StatusUnprocessableEntity, statusErr.GetStatus())
		assert.Contains(t, err.Error(), "too large to load")
	}
}

func TestMapReadErrorUserCanceledQueryReturnsOriginalError(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"}

	err := mapReadError(pgErr)

	assert.Same(t, pgErr, err)
	var statusErr huma.StatusError
	assert.NotErrorAs(t, err, &statusErr)
}
