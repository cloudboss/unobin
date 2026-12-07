package deps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHashUBProjectIgnoresHiddenSymlinks(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755))
	require.NoError(t, os.Symlink("/nonexistent", filepath.Join(dir, ".hidden", "link")))
	require.NoError(t, os.Symlink("/nonexistent", filepath.Join(dir, ".dotlink")))

	hash, err := HashUBProject(os.DirFS(dir))
	require.NoError(t, err)
	assert.True(t, len(hash) > len("sha256:"))
}

func TestResolveVersionHandlesBuildMetadataConsistently(t *testing.T) {
	dep := Dependency{URL: "example.com/lib"}
	tags := []string{"v1.2.3+build1", "v1.2.3+build1.extra"}

	got, err := ResolveVersion(dep, "v1.2.3+build1", tags)
	require.NoError(t, err)
	assert.Equal(t, "v1.2.3+build1", got)

	cands, err := VersionCandidates(dep, "v1.2.3+build1", tags)
	require.NoError(t, err)
	assert.Equal(t, []string{"v1.2.3+build1"}, cands)
}
