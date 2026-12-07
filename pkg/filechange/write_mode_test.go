package filechange

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFileUpdatesModeWhenContentUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.sh")
	body := []byte("#!/bin/sh\necho hi\n")

	change, err := WriteFile(path, body, 0o644)
	require.NoError(t, err)
	assert.Equal(t, ActionCreated, change.Action)

	change, err = WriteFile(path, body, 0o755)
	require.NoError(t, err)
	assert.Equal(t, ActionUpdated, change.Action)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}
