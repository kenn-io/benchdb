package columnar

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/storage"
)

type rowFunc func(...any) error

func (f rowFunc) Scan(targets ...any) error { return f(targets...) }

// Every kind of value a query scans must count: a column left out would let a
// large submission past the limit.
func TestScannedValuesSpendTheReadBudget(t *testing.T) {
	const size = 8000
	text := strings.Repeat("x", size)
	measurements := make([]any, size/8)
	for i := range measurements {
		measurements[i] = 1.5
	}
	var (
		str     string
		pointer *string
		raw     []byte
		data    json.RawMessage
		sparse  []*float64
		dense   []float64
		list    []string
	)
	for name, scan := range map[string]func() (any, error){
		"string":             func() (any, error) { str = text; return &str, nil },
		"nullable string":    func() (any, error) { pointer = &text; return &pointer, nil },
		"bytes":              func() (any, error) { raw = []byte(text); return &raw, nil },
		"JSON":               func() (any, error) { data = json.RawMessage(text); return &data, nil },
		"measurements":       func() (any, error) { target := nullableFloats{&sparse}; return target, target.Scan(measurements) },
		"dense measurements": func() (any, error) { target := denseFloats{&dense}; return target, target.Scan(measurements) },
		"strings":            func() (any, error) { target := stringList{&list}; return target, target.Scan([]any{text}) },
	} {
		t.Run(name, func(t *testing.T) {
			target, err := scan()
			require.NoError(t, err)
			row := metered(storage.WithReadBudget(t.Context(), 5*size), rowFunc(func(...any) error { return nil }))
			var at *time.Time

			require.NoError(t, row.Scan(target, &at))
			for range 4 {
				err = row.Scan(target, &at)
			}

			assert.ErrorIs(t, err, storage.ErrReadTooLarge, "five rows do not fit once their fixed fields count")
		})
	}
}
