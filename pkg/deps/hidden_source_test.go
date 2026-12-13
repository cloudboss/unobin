package deps

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func hiddenDepsFixture(t *testing.T, name string) []byte {
	t.Helper()
	return []byte(ubtest.ReadValidFixture(t, "testdata/ub/hidden-source", name))
}

func TestHiddenUBFilesExcludedAcrossHashScanAndLockWalk(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "project.ub"), hashValidFixture(t, "empty-project"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "main.ub"), hashValidFixture(t, "library-resource"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, ".extra.ub"), hiddenDepsFixture(t, "extra-remote-import"), 0o644,
	))
	nestedDir := filepath.Join(dir, "nested")
	require.NoError(t, os.MkdirAll(nestedDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(nestedDir, "project.ub"), hashValidFixture(t, "empty-project"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(nestedDir, "lib.ub"), hiddenDepsFixture(t, "extra-remote-import"), 0o644,
	))

	pkgs, err := ImportedPackages(dir)
	require.NoError(t, err)
	assert.Empty(t, pkgs)

	src := &resolve.Source{
		FS: fstest.MapFS{
			"main.ub":   &fstest.MapFile{Data: hashValidFixture(t, "library-resource")},
			".extra.ub": &fstest.MapFile{Data: hiddenDepsFixture(t, "extra-remote-import")},
		},
	}
	w := &projectLockWalker{projectLock: NewProjectLock()}
	require.NoError(t, w.walkBodies(src))
}

func TestHashUBProjectStillHashesDeclaredAssetInHiddenDir(t *testing.T) {
	lib := hiddenDepsFixture(t, "hidden-asset-library")
	base := fstest.MapFS{
		"project.ub":     &fstest.MapFile{Data: hashValidFixture(t, "empty-project")},
		"library.ub":     &fstest.MapFile{Data: lib},
		".assets/run.sh": &fstest.MapFile{Data: []byte("echo v1\n")},
	}
	changed := fstest.MapFS{
		"project.ub":     &fstest.MapFile{Data: hashValidFixture(t, "empty-project")},
		"library.ub":     &fstest.MapFile{Data: lib},
		".assets/run.sh": &fstest.MapFile{Data: []byte("echo v2\n")},
	}
	assert.NotEqual(t, hashProject(t, base), hashProject(t, changed))
}
