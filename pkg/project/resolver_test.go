package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/resolve"
)

func TestWrapGoModuleReplacesMatchesSubdirModule(t *testing.T) {
	rootDir := t.TempDir()
	subDir := t.TempDir()
	pkgDir := filepath.Join(subDir, "pkg")
	require.NoError(t, os.MkdirAll(pkgDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(rootDir, "go.mod"),
		[]byte("module example.com/lib\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(subDir, "go.mod"),
		[]byte("module example.com/lib/sub\n\ngo 1.26\n"),
		0o644,
	))

	wrapped, err := WrapGoModuleReplaces(&fakeResolver{}, map[string]string{
		"example.com/lib":     rootDir,
		"example.com/lib/sub": subDir,
	})
	require.NoError(t, err)

	src, err := wrapped.Resolve(&resolve.RemoteImport{URL: "example.com/lib", Subdir: "sub"})
	require.NoError(t, err)
	require.Equal(t, subDir, src.Path)
	require.Equal(t, "sub", src.ProjectSubdir)
	require.Equal(t, "example.com/lib/sub", src.GoImportPath)

	pkgSrc, err := wrapped.Resolve(&resolve.RemoteImport{
		URL:    "example.com/lib",
		Subdir: "sub/pkg",
	})
	require.NoError(t, err)
	require.Equal(t, pkgDir, pkgSrc.Path)
	require.Equal(t, "sub", pkgSrc.ProjectSubdir)
	require.Equal(t, "example.com/lib/sub/pkg", pkgSrc.GoImportPath)
}
