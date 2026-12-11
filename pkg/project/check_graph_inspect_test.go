package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func TestCheckSourceAndSourceGraph(t *testing.T) {
	dir := t.TempDir()
	factoryBody := ubtest.ReadValidFixture(t, "testdata/ub/check", "factory")
	factoryPath := filepath.Join(dir, "factory.ub")
	require.NoError(t, os.WriteFile(factoryPath, []byte(factoryBody), 0o644))

	opts := Options{
		Path:          dir,
		UnobinVersion: "v0.1.0",
	}

	target, err := CheckSource(opts, nil)
	require.NoError(t, err)
	assert.Equal(t, "factory", target.Type)

	dag, name, err := SourceGraph(opts, nil)
	require.NoError(t, err)
	assert.NotNil(t, dag)
	assert.Contains(t, dag.Nodes, "output.message")
	assert.NotEmpty(t, name)

	emptyDir := t.TempDir()
	_, err = CheckSource(Options{Path: emptyDir, UnobinVersion: "v0.1.0"}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no checkable Unobin source")
}

func TestInspectDependenciesListCleanAndVerifyMissingLock(t *testing.T) {
	dir := t.TempDir()
	proj := &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{
			{URL: "example.com/a"}: {Version: "v1.0.0", Indirect: false},
			{URL: "example.com/b"}: {Version: "v1.2.0", Indirect: true},
		},
	}
	require.NoError(t, deps.WriteProject(filepath.Join(dir, deps.ProjectFileName), proj))

	// Missing lock file fails VerifyDependencies cleanly.
	_, err := VerifyDependencies(Options{Path: dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), deps.ProjectLockFileName)

	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "v0.1.0"
	lock.Deps["example.com/a"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "aaa",
	}
	lock.Deps["example.com/b"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.2.0", Commit: "bbb", Hash: "sha256:1234",
	}
	require.NoError(t, deps.WriteProjectLock(filepath.Join(dir, deps.ProjectLockFileName), lock))

	entries, err := ListDependencies(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, DependencyEntry{
		ID: "example.com/a", Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Indirect: false,
	}, entries[0])
	assert.Equal(t, DependencyEntry{
		ID: "example.com/b", Kind: deps.ProjectLockKindUB, Version: "v1.2.0", Indirect: true,
	}, entries[1])

	cacheRoot := t.TempDir()
	importsDir := filepath.Join(cacheRoot, "imports")
	require.NoError(t, os.MkdirAll(filepath.Join(importsDir, "example.com/a"), 0o755))

	cleanOpts := Options{
		NewRemoteResolver: func() (*resolve.RemoteResolver, error) {
			return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
		},
	}
	res, err := CleanDependencies(cleanOpts)
	require.NoError(t, err)
	assert.True(t, res.Removed)
	assert.Equal(t, importsDir, res.Path)

	res2, err := CleanDependencies(cleanOpts)
	require.NoError(t, err)
	assert.False(t, res2.Removed)
}
