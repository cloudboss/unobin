package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSourceProjectDirAbsoluteWhenRelativeWithoutProjectFile(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))

	orig, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(orig) })
	require.NoError(t, os.Chdir(root))

	projectDir, err := sourceProjectDir("sub")
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(projectDir))

	src := sourceForProjectDir(projectDir, "sub")
	assert.Equal(t, projectDir, src.ProjectPath)
	assert.NotNil(t, src.ProjectFS)
}
