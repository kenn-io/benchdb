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
	for name, value := range map[string]struct {
		target any
		scan   func() error
		reset  func()
	}{
		"string":             {&str, func() error { str = text; return nil }, func() { str = "" }},
		"nullable string":    {&pointer, func() error { pointer = &text; return nil }, func() { pointer = nil }},
		"bytes":              {&raw, func() error { raw = []byte(text); return nil }, func() { raw = nil }},
		"JSON":               {&data, func() error { data = json.RawMessage(text); return nil }, func() { data = nil }},
		"measurements":       {nullableFloats{&sparse}, func() error { return nullableFloats{&sparse}.Scan(measurements) }, func() { sparse = nil }},
		"dense measurements": {denseFloats{&dense}, func() error { return denseFloats{&dense}.Scan(measurements) }, func() { dense = nil }},
		"strings":            {stringList{&list}, func() error { return stringList{&list}.Scan([]any{text}) }, func() { list = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			scan := func(limit int) error {
				value.reset()
				row := metered(storage.WithReadBudget(t.Context(), limit), rowFunc(func(...any) error { return value.scan() }))
				return row.Scan(value.target, new(*time.Time))
			}

			require.ErrorIs(t, scan(size-1), storage.ErrReadTooLarge)
			assert.NoError(t, scan(3*size))
		})
	}
}
