package compile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
	projectpkg "github.com/cloudboss/unobin/pkg/project"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/toolchain"
)

func TestCommandsCheckLockedVersionsBeforeResolving(t *testing.T) {
	factory := ubtest.ReadValidFixture(t, "testdata/ub/locked-sources", "factory")
	lib := fstest.MapFS{
		deps.ProjectFileName: {Data: []byte(ubtest.ReadValidFixture(t,
			"testdata/ub/wrap-replaces", "empty-project"))},
		"library.ub": {Data: []byte(ubtest.ReadFixture(t,
			"testdata/ub/build-profiles/valid/shared/library.ub"))},
	}
	hash, err := deps.HashUBProject(lib)
	require.NoError(t, err)
	core, err := filepath.Abs("../..")
	require.NoError(t, err)
	shared := deps.Dependency{URL: "example.com/shared"}
	tests := []struct {
		minimum, locked string
		indirect        bool
	}{
		{minimum: "v1.0.0", locked: "v1.0.0"},
		{minimum: "v1.2.0", locked: "v1.10.0"},
		{minimum: "v1.1.0", locked: "v1.0.0"},
		{minimum: "v1.0.0", locked: "v1.0.0-rc.1", indirect: true},
	}
	var got strings.Builder
	for _, tt := range tests {
		root := t.TempDir()
		opts := compileResultOptions(root)
		opts.ReplaceUnobin = core
		require.NoError(t, os.WriteFile(opts.FactoryPath, []byte(factory), 0o644))
		project := &deps.Project{}
		project.SetRequire(shared, tt.minimum, tt.indirect)
		require.NoError(t, deps.WriteProject(filepath.Join(root, deps.ProjectFileName), project))
		lock := deps.NewProjectLock()
		lock.ToolchainVersion = opts.CLIVersion
		lock.Deps[shared.String()] = &deps.ProjectLockDep{
			Kind: deps.ProjectLockKindUB, Version: tt.locked, Commit: "locked123", Hash: hash,
		}
		path := filepath.Join(root, deps.ProjectLockFileName)
		require.NoError(t, deps.WriteProjectLock(path, lock))
		var calls int
		opts.NewResolver = func(string) (resolve.Resolver, error) {
			calls++
			return &lockedSourceResolver{
				source: &resolve.Source{FS: lib, ProjectFS: lib, Commit: "locked123"}, cached: true,
			}, nil
		}
		source := projectpkg.Options{
			Path: opts.FactoryPath, ReplaceUnobin: core, UnobinVersion: opts.CLIVersion,
			NewResolver: opts.NewResolver,
		}
		_, checkErr := projectpkg.CheckSource(source, nil)
		_, _, graphErr := projectpkg.SourceGraph(source, nil)
		compileErr := Run(opts)
		_, statErr := os.Stat(opts.OutDir)
		fmt.Fprintln(&got, "minimum", tt.minimum, "locked", tt.locked, "indirect", tt.indirect)
		fmt.Fprintln(&got, "check", checkErr)
		fmt.Fprintln(&got, "graph", graphErr)
		fmt.Fprintln(&got, "compile", compileErr)
		fmt.Fprintln(&got, "resolvers", calls, "output absent", errors.Is(statErr, fs.ErrNotExist))
	}
	assert.Equal(t, ubtest.ReadFixture(t, "testdata/locked-versions.txt"), got.String())
}

func TestLockedCompositeAssetChanges(t *testing.T) {
	const dir = "testdata/ub/locked-assets/valid"
	ubtest.Run(t, dir, func(name string, lib []byte) (string, []string) {
		root := t.TempDir()
		opts := compileResultOptions(root)
		factory := ubtest.ReadValidFixture(t, "testdata/ub/locked-sources", "factory")
		require.NoError(t, os.WriteFile(opts.FactoryPath, []byte(factory), 0o644))
		project := []byte(ubtest.ReadValidFixture(
			t, "testdata/ub/wrap-replaces", "empty-project"))
		projectPath := filepath.Join(root, deps.ProjectFileName)
		require.NoError(t, os.WriteFile(projectPath, project, 0o644))
		fsys := fstest.MapFS{
			deps.ProjectFileName: {Data: project},
			"library.ub":         {Data: lib},
			"run.sh":             {Data: []byte("echo one\n"), Mode: 0o644},
			"data":               {Mode: fs.ModeDir | 0o755},
		}
		hash, err := deps.HashUBProject(fsys)
		require.NoError(t, err)
		lock := deps.NewProjectLock()
		lock.ToolchainVersion = opts.CLIVersion
		lock.Deps["example.com/shared"] = &deps.ProjectLockDep{
			Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "locked123", Hash: hash,
		}
		encoded, err := deps.EncodeProjectLock(lock)
		require.NoError(t, err)
		lockPath := filepath.Join(root, deps.ProjectLockFileName)
		require.NoError(t, os.WriteFile(lockPath, encoded, 0o644))
		backend := &lockedSourceResolver{
			source: &resolve.Source{FS: fsys, ProjectFS: fsys, Commit: "locked123"}, cached: true,
		}
		opts.NewResolver = func(string) (resolve.Resolver, error) { return backend, nil }
		result, err := RunResult(opts)
		require.NoError(t, err)
		require.FileExists(t, result.AssetsPath)
		fsys["run.sh"].Mode = 0o600
		unchanged, err := deps.HashUBProject(fsys)
		require.NoError(t, err)
		require.Equal(t, hash, unchanged)

		switch name {
		case "root":
			fsys["run.sh"].Data = []byte("echo two\n")
		case "script":
			fsys["run.sh"].Mode = 0o755
		case "directory":
			fsys["data/empty"] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		}
		check, err := deps.Verify(lock, backend)
		require.NoError(t, err)
		_, compileErr := RunResult(opts)
		var got strings.Builder
		fmt.Fprintln(&got, "checked", check.Checked)
		for _, mismatch := range check.Mismatches {
			fmt.Fprintln(&got, mismatch.ID, mismatch.Message)
		}
		rejected := compileErr != nil && strings.Contains(compileErr.Error(), "hash mismatch")
		fmt.Fprintln(&got, "compile rejected hash mismatch", rejected)
		return got.String(), nil
	})
}

func TestProjectLockUBSourcesUseCacheAndVerifyHash(t *testing.T) {
	fsys := fstest.MapFS{
		deps.ProjectFileName: &fstest.MapFile{Data: []byte(ubtest.ReadValidFixture(
			t, "testdata/ub/wrap-replaces", "empty-project"))},
	}
	hash, err := deps.HashUBProject(fsys)
	require.NoError(t, err)
	backend := &lockedSourceResolver{
		source: &resolve.Source{FS: fsys, Commit: "locked"}, cached: true,
	}
	lock := deps.NewProjectLock()
	lock.Deps["example.com/repo"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "locked", Hash: hash,
	}
	resolver := WrapProjectLockSources(backend, lock)
	ref := &resolve.RemoteImport{URL: "example.com/repo", Version: "v1.0.0"}
	_, err = resolver.Resolve(ref)
	require.NoError(t, err)
	assert.Empty(t, backend.calls)
	lock.Deps["example.com/repo"].Hash = "changed"
	_, err = resolver.Resolve(ref)
	require.ErrorContains(t, err, "hash mismatch")
}

func TestProjectLockGoSourcesUseCommit(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "fetch", true: "cache"}[cached], func(t *testing.T) {
			source := &resolve.Source{Commit: "locked", ModulePath: "example.com/repo/lib/v2"}
			backend := &lockedSourceResolver{source: source, cached: cached}
			lock := deps.NewProjectLock()
			lock.Deps["example.com/repo//lib"] = &deps.ProjectLockDep{
				Kind: deps.ProjectLockKindGo, Version: "v2.0.0-rc.1", Commit: "locked",
			}
			ref := &resolve.RemoteImport{
				URL: "example.com/repo", Subdir: "lib/service", Version: "v2.0.0-rc.1",
			}
			got, err := WrapProjectLockSources(backend, lock).Resolve(ref)
			require.NoError(t, err)
			assert.Same(t, source, got)
			assert.Equal(t, "v2.0.0-rc.1", ref.Version)
			assert.Equal(t, "v2.0.0-rc.1", lock.Deps["example.com/repo//lib"].Version)
			if cached {
				assert.Empty(t, backend.calls)
			} else {
				require.Len(t, backend.calls, 1)
				assert.Equal(t, "locked", backend.calls[0].Version)
				assert.Equal(t, "lib", backend.calls[0].ProjectSubdir)
				assert.Equal(t, "lib/service", backend.calls[0].PackageSubdir)
			}
			assert.Equal(t, []string{"locked"}, backend.cacheCommits)
		})
	}
}

func TestProjectLockGoSourceNeverFallsBackFromMissingCommit(t *testing.T) {
	unavailable := errors.New("commit unavailable")
	backend := &lockedSourceResolver{err: unavailable}
	lock := deps.NewProjectLock()
	lock.Deps["example.com/repo"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "locked",
	}
	_, err := WrapProjectLockSources(backend, lock).Resolve(&resolve.RemoteImport{
		URL: "example.com/repo", Version: "v1.0.0",
	})
	require.ErrorIs(t, err, unavailable)
	require.Len(t, backend.calls, 1)
	assert.Equal(t, "locked", backend.calls[0].Version)
}

func TestProjectLockGoSourceReportsCacheFailure(t *testing.T) {
	cacheFailure := errors.New("cache unreadable")
	backend := &lockedSourceResolver{cacheErr: cacheFailure}
	lock := deps.NewProjectLock()
	lock.Deps["example.com/repo"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v1.0.0", Commit: "locked",
	}
	_, err := WrapProjectLockSources(backend, lock).Resolve(&resolve.RemoteImport{
		URL: "example.com/repo", Version: "v1.0.0",
	})
	require.ErrorIs(t, err, cacheFailure)
	assert.Empty(t, backend.calls)
}

type lockedSourceResolver struct {
	source       *resolve.Source
	cached       bool
	err          error
	cacheErr     error
	calls        []resolve.RemoteImport
	cacheCommits []string
}

func (r *lockedSourceResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	ri := ref.(*resolve.RemoteImport)
	r.calls = append(r.calls, *ri)
	return r.source, r.err
}

func (r *lockedSourceResolver) CachedSource(
	_ *resolve.RemoteImport, commit string,
) (*resolve.Source, bool, error) {
	r.cacheCommits = append(r.cacheCommits, commit)
	return r.source, r.cached, r.cacheErr
}

func TestUnobinImportGuardPreservesCachedSource(t *testing.T) {
	fsys := fstest.MapFS{
		deps.ProjectFileName: &fstest.MapFile{Data: []byte(ubtest.ReadValidFixture(
			t, "testdata/ub/wrap-replaces", "empty-project"))},
	}
	hash, err := deps.HashUBProject(fsys)
	require.NoError(t, err)
	backend := &lockedSourceResolver{
		source: &resolve.Source{FS: fsys, Commit: "locked"},
		cached: true,
		err:    errors.New("network disabled"),
	}
	lock := deps.NewProjectLock()
	lock.Deps["example.com/repo"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "locked", Hash: hash,
	}

	guard := projectpkg.WrapUnobinImportGuard(backend)
	resolver := WrapProjectLockSources(guard, lock)
	_, err = resolver.Resolve(&resolve.RemoteImport{URL: "example.com/repo", Version: "v1.0.0"})
	require.NoError(t, err)
	assert.Empty(t, backend.calls)
	assert.Equal(t, []string{"locked", "locked"}, backend.cacheCommits)

	type cachedSourceResolver interface {
		CachedSource(*resolve.RemoteImport, string) (*resolve.Source, bool, error)
	}
	cache, ok := guard.(cachedSourceResolver)
	require.True(t, ok, "unobinImportGuard should implement CachedSource")
	_, found, err := cache.CachedSource(
		&resolve.RemoteImport{URL: toolchain.UnobinModulePath}, "locked",
	)
	require.ErrorContains(t, err, toolchain.UnobinModulePath)
	assert.False(t, found)
	assert.Len(t, backend.cacheCommits, 2)
}

func TestReplaceResolverPreservesCachedSource(t *testing.T) {
	localDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(localDir, deps.ProjectFileName),
		[]byte(ubtest.ReadValidFixture(t, "testdata/ub/wrap-replaces", "empty-project")),
		0o644,
	))

	otherSource := &resolve.Source{Commit: "locked"}
	backend := &lockedSourceResolver{
		source: otherSource,
		cached: true,
		err:    errors.New("network disabled"),
	}
	wrapped, err := WrapReplaces(backend, t.TempDir(), "", map[deps.Dependency]string{
		{URL: "example.com/replaced"}: localDir,
	})
	require.NoError(t, err)

	type cachedSourceResolver interface {
		CachedSource(*resolve.RemoteImport, string) (*resolve.Source, bool, error)
	}
	cache, ok := wrapped.(cachedSourceResolver)
	require.True(t, ok, "replaceResolver should implement CachedSource")

	got, found, err := cache.CachedSource(&resolve.RemoteImport{URL: "example.com/other"}, "locked")
	require.NoError(t, err)
	require.True(t, found)
	assert.Same(t, otherSource, got)
	assert.Equal(t, []string{"locked"}, backend.cacheCommits)
	assert.Empty(t, backend.calls)

	repl, found, err := cache.CachedSource(
		&resolve.RemoteImport{URL: "example.com/replaced"}, "locked",
	)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "replace", repl.Commit)
	assert.Equal(t, localDir, repl.Path)
	assert.Len(t, backend.cacheCommits, 1)
}

func TestCompileRunUsesCachedLockedSourceOffline(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "factory.ub"),
		[]byte(ubtest.ReadValidFixture(t, "testdata/ub/locked-sources", "factory")),
		0o644,
	))
	emptyProject := ubtest.ReadValidFixture(t, "testdata/ub/wrap-replaces", "empty-project")
	require.NoError(t, os.WriteFile(
		filepath.Join(root, deps.ProjectFileName),
		[]byte(emptyProject),
		0o644,
	))

	libFS := fstest.MapFS{
		deps.ProjectFileName: &fstest.MapFile{Data: []byte(emptyProject)},
		"library.ub": &fstest.MapFile{Data: []byte(ubtest.ReadFixture(
			t, "testdata/ub/build-profiles/valid/shared/library.ub"))},
	}
	hash, err := deps.HashUBProject(libFS)
	require.NoError(t, err)

	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "v0.1.0"
	lock.Deps["example.com/shared"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "locked123", Hash: hash,
	}
	lockData, err := deps.EncodeProjectLock(lock)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, deps.ProjectLockFileName), lockData, 0o644))

	backend := &lockedSourceResolver{
		source: &resolve.Source{FS: libFS, ProjectFS: libFS, Commit: "locked123"},
		cached: true,
		err:    errors.New("network disabled"),
	}
	err = Run(Options{
		FactoryPath: filepath.Join(root, "factory.ub"),
		OutDir:      filepath.Join(root, "build"),
		StackName:   "demo",
		LibraryPath: "example.com/demo",
		GoVersion:   toolchain.GoVersion,
		Version:     "v1.2.3",
		CLIVersion:  "v0.1.0",
		NewResolver: func(string) (resolve.Resolver, error) { return backend, nil },
	})
	require.NoError(t, err)
	assert.Empty(t, backend.calls)
	assert.NotEmpty(t, backend.cacheCommits)
}
