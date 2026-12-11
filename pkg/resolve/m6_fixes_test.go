package resolve

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckLocalPathSymlinksHandlesRelativeImporterDir(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "app")
	libDir := filepath.Join(root, "lib")
	require.NoError(t, os.MkdirAll(appDir, 0o755))
	require.NoError(t, os.MkdirAll(libDir, 0o755))

	orig, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(orig) })
	require.NoError(t, os.Chdir(appDir))

	require.NoError(t, checkLocalPathSymlinks(".", "../lib"))
}

func TestCheckLocalPathSymlinksRejectsSymlinkBeforeDotDot(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "app")
	outsideDir := filepath.Join(root, "outside")
	safeDir := filepath.Join(appDir, "safe")
	require.NoError(t, os.MkdirAll(appDir, 0o755))
	require.NoError(t, os.MkdirAll(outsideDir, 0o755))
	require.NoError(t, os.MkdirAll(safeDir, 0o755))
	require.NoError(t, os.Symlink(outsideDir, filepath.Join(appDir, "link")))

	err := checkLocalPathSymlinks(appDir, "link/../safe")
	require.Error(t, err)
	require.Contains(t, err.Error(), "symlink")
}
