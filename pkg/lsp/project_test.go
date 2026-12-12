package lsp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/projectmarker"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func TestProjectCacheUsesNearestMarker(t *testing.T) {
	root := writeUBProject(t, nil, nil)
	nested := filepath.Join(root, "src", "nested")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	path := filepath.Join(nested, "factory.ub")

	cache := NewProjectCache("")
	project, err := cache.ProjectForPath(path)
	require.NoError(t, err)
	require.Equal(t, root, project.Root)
	require.Equal(t, projectmarker.UB, project.Marker.Kind)
}

func TestProjectCacheInvalidatesProjectFiles(t *testing.T) {
	root := writeUBProject(t, nil, deps.NewProjectLock())
	path := filepath.Join(root, "factory.ub")
	cache := NewProjectCache("")

	first, err := cache.ProjectForPath(path)
	require.NoError(t, err)
	cache.InvalidatePath(filepath.Join(root, deps.ProjectFileName))
	second, err := cache.ProjectForPath(path)
	require.NoError(t, err)
	require.NotSame(t, first, second)

	cache.InvalidatePath(filepath.Join(root, deps.ProjectLockFileName))
	third, err := cache.ProjectForPath(path)
	require.NoError(t, err)
	require.NotSame(t, second, third)
}

func TestProjectCacheUsesWorkspaceRootForLooseFiles(t *testing.T) {
	root := t.TempDir()
	cache := NewProjectCache(root)

	project, err := cache.ProjectForPath(filepath.Join(root, "loose.ub"))
	require.NoError(t, err)
	require.Equal(t, root, project.Root)
	require.Equal(t, projectmarker.None, project.Marker.Kind)
}

func TestProjectCacheChoosesMatchingWorkspaceRoot(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	cache := NewProjectCache("")
	cache.SetWorkspaceRoots([]string{first, second})

	project, err := cache.ProjectForPath(filepath.Join(second, "loose.ub"))
	require.NoError(t, err)
	require.Equal(t, second, project.Root)
}

func TestProjectCacheInvalidatesGoSources(t *testing.T) {
	root := t.TempDir()
	writeGoMod(t, root, "example.com/app")
	goFile := filepath.Join(root, "library.go")
	require.NoError(t, os.WriteFile(goFile, []byte("package app\n"), 0o644))
	cache := NewProjectCache("")

	first, err := cache.ProjectForPath(goFile)
	require.NoError(t, err)
	cache.InvalidatePath(goFile)
	second, err := cache.ProjectForPath(goFile)
	require.NoError(t, err)
	require.NotSame(t, first.GoIndex, second.GoIndex)
}

func TestProjectCacheIncludesCurrentUnobinSchemaRoot(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	cache := NewProjectCache("")

	require.Contains(t, cache.schemaRoots, goschema.ModuleRoot{
		Path: libraryapi.UnobinModulePath,
		Dir:  repoRoot,
	})
}

func TestImportResolverServesLocalImports(t *testing.T) {
	root := writeUBProject(t, nil, nil)
	lib := filepath.Join(root, "lib")
	require.NoError(t, os.MkdirAll(lib, 0o755))
	cache := NewProjectCache("")
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(&resolve.LocalImport{Path: "./lib"})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, lib, src.Path)
}

func TestImportResolverServesProjectReplacements(t *testing.T) {
	dep := deps.Dependency{URL: "example.com/lib"}
	root := writeUBProject(t, nil, &deps.ProjectLock{})
	local := filepath.Join(root, "local-lib")
	require.NoError(t, os.MkdirAll(local, 0o755))
	writeGoMod(t, local, "example.com/lib")
	require.NoError(t, deps.WriteProject(filepath.Join(root, deps.ProjectFileName), &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace:  map[deps.Dependency]string{dep: "./local-lib"},
	}))
	cache := NewProjectCache("")
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)
	ref, err := resolve.ParseImportRef("example.com/lib")
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(ref)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, local, src.Path)
}

func TestImportResolverPrefersProjectReplacementOverLock(t *testing.T) {
	dep := deps.Dependency{URL: "example.com/lib"}
	cacheRoot := t.TempDir()
	cached := filepath.Join(cacheRoot, "imports", "example.com/lib", "abc123")
	require.NoError(t, os.MkdirAll(cached, 0o755))
	writeGoMod(t, cached, "example.com/lib")

	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "dev"
	lock.Deps["example.com/lib"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "abc123",
	}
	root := writeUBProject(t, &deps.Project{
		Requires: map[deps.Dependency]deps.Requirement{},
		Replace:  map[deps.Dependency]string{dep: "./local-lib"},
	}, lock)
	local := filepath.Join(root, "local-lib")
	require.NoError(t, os.MkdirAll(local, 0o755))
	writeGoMod(t, local, "example.com/lib")

	cache := newProjectCacheWithRemote("", func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
	})
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)
	ref, err := resolve.ParseImportRef("example.com/lib")
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(ref)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, local, src.Path)
}

func TestImportResolverServesCachedProjectLockImports(t *testing.T) {
	cacheRoot := t.TempDir()
	cached := filepath.Join(cacheRoot, "imports", "example.com/lib", "abc123")
	require.NoError(t, os.MkdirAll(cached, 0o755))
	writeGoMod(t, cached, "example.com/lib")
	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "dev"
	lock.Deps["example.com/lib"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "abc123",
	}
	root := writeUBProject(t, nil, lock)
	cache := newProjectCacheWithRemote("", func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
	})
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)
	ref, err := resolve.ParseImportRef("example.com/lib")
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(ref)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, cached, src.Path)
	require.Equal(t, "example.com/lib", src.ModulePath)
	require.Equal(t, "example.com/lib", src.GoImportPath)
}

func TestImportResolverServesCachedProjectLockPackageImports(t *testing.T) {
	cacheRoot := t.TempDir()
	cached := filepath.Join(cacheRoot, "imports", "example.com/lib", "abc123")
	pkg := filepath.Join(cached, "ub", "helloer")
	require.NoError(t, os.MkdirAll(pkg, 0o755))
	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "dev"
	lock.Deps["example.com/lib"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "abc123", Hash: "sha256:test",
	}
	root := writeUBProject(t, nil, lock)
	cache := newProjectCacheWithRemote("", func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: cacheRoot}, nil
	})
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)
	ref, err := resolve.ParseImportRef("example.com/lib//ub/helloer")
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(ref)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, pkg, src.Path)
	require.Equal(t, cached, src.ProjectPath)
	require.Empty(t, src.ProjectSubdir)
	require.Equal(t, "ub/helloer", src.PackageSubdir)
}

func TestProjectAddsGoModuleRootFromResolvedSource(t *testing.T) {
	project := &Project{}
	moduleRoot := t.TempDir()
	writeGoMod(t, moduleRoot, "example.com/lib")
	pkg := filepath.Join(moduleRoot, "pkg")
	require.NoError(t, os.MkdirAll(pkg, 0o755))

	project.EnsureGoModuleRoot(&resolve.Source{Path: pkg})
	require.Equal(t, []goschema.ModuleRoot{{Path: "example.com/lib", Dir: moduleRoot}},
		project.GoModuleRoots)
	firstIndex := project.GoIndex

	project.EnsureGoModuleRoot(&resolve.Source{Path: pkg})
	require.Same(t, firstIndex, project.GoIndex)
	require.Len(t, project.GoModuleRoots, 1)
}

func TestProjectCacheInvalidatesExternalGoModuleSource(t *testing.T) {
	ubRoot := writeUBProject(t, nil, nil)
	moduleRoot := t.TempDir()
	writeGoMod(t, moduleRoot, "example.com/lib")
	project := &Project{
		Root: ubRoot,
		GoModuleRoots: []goschema.ModuleRoot{{
			Path: "example.com/lib",
			Dir:  moduleRoot,
		}},
		GoIndex: goschema.NewSourceIndexCache(goschema.ModuleRoot{
			Path: "example.com/lib",
			Dir:  moduleRoot,
		}),
	}
	cache := NewProjectCache("")
	cache.projects[ubRoot] = project
	oldIndex := project.GoIndex

	cache.InvalidatePath(filepath.Join(moduleRoot, "library.go"))
	require.NotSame(t, oldIndex, project.GoIndex)
}

func TestImportResolverMissingRemoteCacheReturnsNoSource(t *testing.T) {
	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "dev"
	lock.Deps["example.com/lib"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "missing",
	}
	root := writeUBProject(t, nil, lock)
	cache := newProjectCacheWithRemote("", func() (cachedRemoteSource, error) {
		return &resolve.RemoteResolver{CacheRoot: t.TempDir()}, nil
	})
	project, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)
	ref, err := resolve.ParseImportRef("example.com/lib")
	require.NoError(t, err)

	src, ok, err := project.Resolver.ResolveNoFetch(ref)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, src)
}

func TestProjectCacheEditInvalidationDoesNotResolveRemote(t *testing.T) {
	fake := &countingCachedRemote{}
	root := writeUBProject(t, nil, nil)
	cache := newProjectCacheWithRemote("", func() (cachedRemoteSource, error) {
		return fake, nil
	})
	_, err := cache.ProjectForPath(filepath.Join(root, deps.ProjectFileName))
	require.NoError(t, err)

	cache.InvalidatePath(filepath.Join(root, "factory.ub"))
	require.Zero(t, fake.calls)
}

func TestProjectCachePreservesGoIndexOnUBSave(t *testing.T) {
	root := writeUBProject(t, nil, nil)
	factory := filepath.Join(root, "factory.ub")
	cache := NewProjectCache("")

	first, err := cache.ProjectForPath(factory)
	require.NoError(t, err)
	_, err = cache.compositeFiles(root)
	require.NoError(t, err)
	require.Contains(t, cache.compositeDirs, root)
	cache.cacheAssetSet(factory+"\x00a\x00file.txt", &asset.Set{})

	cache.InvalidatePath(factory)
	second, err := cache.ProjectForPath(factory)
	require.NoError(t, err)
	require.Same(t, first, second)
	require.Same(t, first.GoIndex, second.GoIndex)
	require.Empty(t, cache.compositeDirs)
	require.Empty(t, cache.assetSets)
}

func TestProjectEnsureGoModuleRootPreservesGoIndex(t *testing.T) {
	firstRoot := t.TempDir()
	secondRoot := t.TempDir()
	writeGoMod(t, firstRoot, "example.com/first")
	writeGoMod(t, secondRoot, "example.com/second")
	project := &Project{}

	project.EnsureGoModuleRoot(&resolve.Source{Path: firstRoot})
	firstIndex := project.GoIndex
	require.NotNil(t, firstIndex)

	project.EnsureGoModuleRoot(&resolve.Source{Path: secondRoot})
	require.Same(t, firstIndex, project.GoIndex)
	require.Len(t, project.GoModuleRoots, 2)
}

func TestProjectCacheReplacesAssetSetForSameDocument(t *testing.T) {
	cache := NewProjectCache("")
	first := &asset.Set{}
	second := &asset.Set{}
	cache.cacheAssetSet("/tmp/factory.ub\x00cfg\x00a.txt", first)
	cache.cacheAssetSet("/tmp/factory.ub\x00cfg\x00b.txt", second)
	require.Len(t, cache.assetSets, 1)
	require.Same(t, second, cache.cachedAssetSet("/tmp/factory.ub\x00cfg\x00b.txt"))
}

type countingCachedRemote struct {
	calls int
}

func (r *countingCachedRemote) CachedSource(
	ref *resolve.RemoteImport,
	commit string,
) (*resolve.Source, bool, error) {
	r.calls++
	return nil, false, nil
}

func writeUBProject(t *testing.T, project *deps.Project, lock *deps.ProjectLock) string {
	t.Helper()
	root := t.TempDir()
	if project == nil {
		project = &deps.Project{
			Requires: map[deps.Dependency]deps.Requirement{},
			Replace:  map[deps.Dependency]string{},
		}
	}
	require.NoError(t, deps.WriteProject(filepath.Join(root, deps.ProjectFileName), project))
	if lock != nil {
		if lock.Version == 0 {
			lock.Version = deps.CurrentProjectLockVersion
		}
		if lock.ToolchainVersion == "" {
			lock.ToolchainVersion = "dev"
		}
		if lock.Deps == nil {
			lock.Deps = map[string]*deps.ProjectLockDep{}
		}
		require.NoError(t, deps.WriteProjectLock(filepath.Join(root, deps.ProjectLockFileName), lock))
	}
	return root
}

func writeGoMod(t *testing.T, dir string, modulePath string) {
	t.Helper()
	body := []byte("module " + modulePath + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), body, 0o644))
}

func TestCachedUnobinModuleRootFindsGoModCache(t *testing.T) {
	cacheDir := t.TempDir()
	modDir := filepath.Join(cacheDir, "github.com", "cloudboss", "unobin@v0.5.0")
	require.NoError(t, os.MkdirAll(modDir, 0o755))
	t.Setenv("GOMODCACHE", cacheDir)

	root, ok := cachedUnobinModuleRoot("v0.5.0+dirty")
	require.True(t, ok)
	require.Equal(t, modDir, root.Dir)

	_, ok = cachedUnobinModuleRoot("dev")
	require.False(t, ok)
}
