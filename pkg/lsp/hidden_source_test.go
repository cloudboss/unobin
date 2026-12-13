package lsp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func lspHiddenFixture(t *testing.T, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/hidden-source", name)
}

func TestCompositeFilesIgnoreHiddenUBFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "main.ub"), []byte(lspHiddenFixture(t, "main")), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".disk-hidden.ub"), []byte(lspHiddenFixture(t, "extra")), 0o644,
	))

	cache := NewProjectCache(dir)
	cache.updateDocument(&Document{
		Path: filepath.Join(dir, ".unsaved-hidden.ub"),
		Text: lspHiddenFixture(t, "extra"),
	}, false)

	files, err := cache.compositeFiles(dir)
	require.NoError(t, err)
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f.path))
	}
	assert.Equal(t, []string{"main.ub"}, names)
}
