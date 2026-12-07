package ownedoutput

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishUpdatesModeWhenContentUnchanged(t *testing.T) {
	dir := t.TempDir()
	gen := Generator{Name: "demo", Version: "v1"}
	body := []byte("#!/bin/sh\necho ok\n")

	_, err := Apply(dir, gen, []File{
		{Path: "script.sh", Content: body, Mode: 0o644},
	})
	require.NoError(t, err)
	_, err = Apply(dir, gen, []File{
		{Path: "script.sh", Content: body, Mode: 0o755},
	})
	require.NoError(t, err)

	info, err := os.Stat(filepath.Join(dir, "script.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}
