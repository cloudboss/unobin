package local

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	localencrypt "github.com/cloudboss/unobin/pkg/encrypters/local"
)

func TestLocalStoreCreatesPrivateDirectories(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "state")
	store, err := NewStore(root, "fac", "dev", localencrypt.Noop{})
	require.NoError(t, err)

	info, err := os.Stat(store.dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}
