package buildinfo_test

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Image and release builds set these with link flags; renaming the package or a
// variable would otherwise make them silently do nothing.
func TestLinkFlagsDescribeTheBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	const buildinfo = "-X go.kenn.io/benchdb/internal/buildinfo."
	out, err := exec.CommandContext(t.Context(), "go", "run", "-ldflags",
		buildinfo+"version=v1.2.3 "+buildinfo+"revision=0123456789abcdef0123456789abcdef01234567 "+
			buildinfo+"date=2026-12-29T10:00:00Z",
		"./testdata/printsummary").CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, "v1.2.3 (0123456789ab, 2026-12-29T10:00:00Z)", string(out))
}
