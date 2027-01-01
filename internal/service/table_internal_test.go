package service

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLayOutKeepsTheNewestVersionsOnEitherAxis(t *testing.T) {
	const versions = maxTableRows + 1
	commits := make([]TrendCommit, versions)
	var entries []tableEntry // newest first
	for i := versions - 1; i >= 0; i-- {
		commits[i] = TrendCommit{Sha: strconv.Itoa(i)}
		entries = append(entries, tableEntry{machine: "current", runTag: strconv.Itoa(i), point: TrendPoint{Commit: i, Value: 1}})
	}
	entries = append(entries, tableEntry{machine: "retired", runTag: "0", point: TrendPoint{Value: 1}})
	version, newest := propertyRunTag+"version", strconv.Itoa(versions-1)

	parts, trimmed, err := layOut(TableQuery{Rows: version, Columns: PropertyMachine}, nil, commits, entries)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.True(t, trimmed)
	require.Len(t, parts[0].Rows, maxTableRows)
	assert.Equal(t, []string{"1", newest}, []string{parts[0].Rows[0].Label, parts[0].Rows[maxTableRows-1].Label})
	require.Len(t, parts[0].Columns, 1, "the retired machine has no result in these versions")
	assert.Equal(t, "current", parts[0].Columns[0].Label)

	parts, trimmed, err = layOut(TableQuery{Rows: PropertyMachine, Columns: version}, nil, commits, entries)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.True(t, trimmed)
	assert.Len(t, parts[0].Columns, maxTableColumns)
	assert.Equal(t, newest, parts[0].Columns[maxTableColumns-1].Label)
	assert.Len(t, parts[0].Rows, 1)

	_, trimmed, err = layOut(TableQuery{Rows: version, Columns: PropertyMachine}, nil, commits, entries[:maxTableRows])
	require.NoError(t, err)
	assert.False(t, trimmed, "as many as fit")
}
