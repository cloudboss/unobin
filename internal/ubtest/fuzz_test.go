package ubtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectFuzzSeedsDeduplicatesAndCapsSize(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "nested")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.ub"), []byte("a: 1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "dup.ub"), []byte("a: 1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.ub"), []byte("b: 2\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "big.ub"), []byte("big: '1234567890'\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ignore.txt"), []byte("x: 3\n"), 0o644))

	seeds, err := CollectFuzzSeeds(10, dir)
	require.NoError(t, err)
	assert.Equal(t, [][]byte{[]byte("a: 1\n"), []byte("b: 2\n")}, seeds)
}
