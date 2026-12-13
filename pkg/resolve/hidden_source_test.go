package resolve

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func hiddenSourceFixture(t *testing.T, name string) []byte {
	t.Helper()
	return []byte(ubtest.ReadValidFixture(t, "testdata/ub/hidden-source", name))
}

func TestSourceInspectionIgnoresHiddenUBFiles(t *testing.T) {
	extra := hiddenSourceFixture(t, "extra")
	main := hiddenSourceFixture(t, "main")

	onlyHidden := &Source{FS: fstest.MapFS{
		".extra.ub": &fstest.MapFile{Data: extra},
	}}
	assert.False(t, HasCompositeExports(onlyHidden))
	assert.Equal(t, SourceInvalid, ClassifySource(onlyHidden).Kind)
	files, err := readUBSourceFiles(onlyHidden)
	require.NoError(t, err)
	assert.Empty(t, files)

	mixed := &Source{FS: fstest.MapFS{
		"main.ub":   &fstest.MapFile{Data: main},
		".extra.ub": &fstest.MapFile{Data: extra},
	}}
	assert.True(t, HasCompositeExports(mixed))
	assert.Equal(t, SourceUBLibrary, ClassifySource(mixed).Kind)

	lib, err := ParseUBLibrarySource(mixed)
	require.NoError(t, err)
	var names []string
	for _, entry := range lib.CompositeEntries() {
		names = append(names, entry.Name)
	}
	assert.Equal(t, []string{"thing"}, names)

	files, err = readUBSourceFiles(mixed)
	require.NoError(t, err)
	assert.Equal(t, map[string][]byte{"main.ub": main}, files)
}

func TestImportsRejectHiddenDirectorySegments(t *testing.T) {
	for _, raw := range []string{
		"./.hidden",
		"../.hidden",
		"./sub/.hidden",
		"github.com/owner/repo//.hidden",
		"github.com/owner/repo//sub/.hidden",
		"github.com/owner/.hidden",
	} {
		t.Run("parse "+raw, func(t *testing.T) {
			_, err := ParseImportRef(raw)
			require.Error(t, err)
			assert.ErrorContains(t, err, "hidden")
		})
	}

	root := t.TempDir()
	hiddenDir := filepath.Join(root, ".hidden")
	require.NoError(t, os.MkdirAll(hiddenDir, 0o755))
	require.NoError(
		t, os.WriteFile(filepath.Join(hiddenDir, "main.ub"), hiddenSourceFixture(t, "main"), 0o644),
	)

	_, err := NewLocalResolver(root).Resolve(&LocalImport{Path: "./.hidden"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "hidden")

	diskParent := &Source{Path: root, FS: os.DirFS(root)}
	_, err = ResolveLocalSource(&LocalImport{Path: "./.hidden"}, diskParent)
	require.Error(t, err)
	assert.ErrorContains(t, err, "hidden")

	memParent := &Source{FS: fstest.MapFS{
		".hidden/main.ub": &fstest.MapFile{Data: hiddenSourceFixture(t, "main")},
	}}
	_, err = ResolveLocalSource(&LocalImport{Path: "./.hidden"}, memParent)
	require.Error(t, err)
	assert.ErrorContains(t, err, "hidden")
}
