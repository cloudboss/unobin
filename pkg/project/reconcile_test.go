package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/toolchain"
)

func TestGetRejectsParentOfReplacedImport(t *testing.T) {
	root := t.TempDir()
	factory := ubtest.ReadValidFixture(t, "../deps/testdata/ub/project-lockwalk",
		"reject-parent-project-import")
	require.NoError(t, os.WriteFile(filepath.Join(root, "factory.ub"), []byte(factory), 0o644))
	parent := deps.Dependency{URL: "example.com/repo"}
	child := deps.Dependency{URL: parent.URL, Subdir: "ub/project-b/comprehensions"}
	local := candidateLibrarySource(t, child.URL+"/"+child.Subdir, "1.0")
	project := &deps.Project{Replace: map[deps.Dependency]string{child: local.Path}}
	path := filepath.Join(root, deps.ProjectFileName)
	require.NoError(t, deps.WriteProject(path, project))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	stubRecordingDependencyResolver(t, map[string]*resolve.Source{
		remoteSourceKey(parent.URL, "", "v0.1.0"): candidateLibrarySource(t, parent.URL, "1.0"),
	}, nil)
	core, err := filepath.Abs("../..")
	require.NoError(t, err)
	options := testOptions(Options{Path: root, ReplaceUnobin: core})
	options.ListTags = func(string) ([]string, error) { return []string{"v0.1.0"}, nil }
	_, err = UpdateDependency(options, parent.String())
	require.Error(t, err)
	assert.Equal(t, ubtest.ReadFixture(t, "testdata/replaced-parent.txt"), err.Error()+"\n")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, data)
	assert.NoFileExists(t, filepath.Join(root, deps.ProjectLockFileName))
}

func TestSyncUsesTheReplacementThatOwnsThePackage(t *testing.T) {
	factory := ubtest.ReadValidFixture(t, "../deps/testdata/ub/project-lockwalk",
		"reject-parent-project-import")
	parent := deps.Dependency{URL: "example.com/repo"}
	child := deps.Dependency{URL: parent.URL, Subdir: "ub/project-b/comprehensions"}
	local := candidateLibrarySource(t, child.URL+"/"+child.Subdir, "1.0")
	core, err := filepath.Abs("../..")
	require.NoError(t, err)
	tests := []struct {
		name     string
		required deps.Dependency
		locked   deps.Dependency
	}{
		{name: "parent requirement", required: parent},
		{name: "parent lock", locked: parent},
		{name: "child lock", required: parent, locked: child},
		{name: "child requirement", required: child, locked: child},
	}
	var got strings.Builder
	for _, tt := range tests {
		root := t.TempDir()
		path := filepath.Join(root, deps.ProjectFileName)
		lockPath := filepath.Join(root, deps.ProjectLockFileName)
		require.NoError(t, os.WriteFile(filepath.Join(root, "factory.ub"), []byte(factory), 0o644))
		project := &deps.Project{Replace: map[deps.Dependency]string{child: local.Path}}
		if tt.required.URL != "" {
			project.SetRequire(tt.required, "v0.1.0", false)
		}
		require.NoError(t, deps.WriteProject(path, project))
		if tt.locked.URL != "" {
			lock := deps.NewProjectLock()
			lock.ToolchainVersion = "v0.1.0"
			lock.Deps[tt.locked.String()] = &deps.ProjectLockDep{
				Kind: deps.ProjectLockKindGo, Version: "v0.2.0", Commit: "old",
			}
			require.NoError(t, deps.WriteProjectLock(lockPath, lock))
		}
		calls := stubRecordingDependencyResolver(t, nil, nil)
		options := testOptions(Options{Path: root, ReplaceUnobin: core})
		for range 2 {
			result, err := SyncDependencies(options)
			require.NoError(t, err, tt.name)
			require.Equal(t, 1, result.Direct)
			require.Zero(t, result.Indirect)
			project, err = deps.ReadProject(os.DirFS(root))
			require.NoError(t, err)
			lock, err := deps.ReadProjectLock(os.DirFS(root))
			require.NoError(t, err)
			require.Empty(t, lock.Deps)
			require.Empty(t, *calls)
			fmt.Fprintln(&got, tt.name, project.DirectRequireVersions())
		}
	}
	assert.Equal(t, ubtest.ReadFixture(t, "testdata/replaced-imports.txt"), got.String())
}

func TestDirectRequirementsMultiPackageImportKeepsVersion(t *testing.T) {
	dep := deps.Dependency{URL: "example.com/repo"}
	imported := map[deps.RemotePackage]bool{
		{URL: "example.com/repo", Subdir: "a"}: true,
		{URL: "example.com/repo", Subdir: "b"}: true,
	}

	rootFS := fstest.MapFS{
		"go.mod": &fstest.MapFile{Data: []byte("module example.com/repo\n\ngo 1.26.2\n")},
		"a/a.go": &fstest.MapFile{Data: []byte("package a\n")},
		"b/b.go": &fstest.MapFile{Data: []byte("package b\n")},
	}
	subFS := func(dir string) fstest.MapFS {
		return fstest.MapFS{
			dir + ".go": &fstest.MapFile{Data: []byte("package " + dir + "\n")},
		}
	}
	resolver := &fakeResolver{
		remotes: map[string]*resolve.Source{
			remoteSourceKey(dep.URL, "", "v1.2.0"): {
				FS: rootFS, ProjectFS: rootFS,
			},
			remoteSourceKey(dep.URL, "a", "v1.2.0"): {
				FS: subFS("a"), ProjectFS: rootFS,
			},
			remoteSourceKey(dep.URL, "b", "v1.2.0"): {
				FS: subFS("b"), ProjectFS: rootFS,
			},
		},
	}
	listTags := func(url string) ([]string, error) {
		require.Equal(t, dep.URL, url)
		return []string{"v1.2.0"}, nil
	}

	cases := []struct {
		name        string
		manifest    *deps.Project
		projectLock *deps.ProjectLock
		wantVersion string
	}{
		{
			name:        "discovered from tags",
			manifest:    &deps.Project{},
			wantVersion: "v1.2.0",
		},
		{
			name:     "from project-lock",
			manifest: &deps.Project{},
			projectLock: &deps.ProjectLock{
				Version: deps.CurrentProjectLockVersion,
				Deps: map[string]*deps.ProjectLockDep{
					dep.String(): {
						Kind:    deps.ProjectLockKindGo,
						Version: "v1.1.0",
						Commit:  "abc123",
					},
				},
			},
			wantVersion: "v1.1.0",
		},
		{
			name: "from replace",
			manifest: &deps.Project{
				Replace: map[deps.Dependency]string{dep: "./local-repo"},
			},
			wantVersion: deps.ReplacementSentinel,
		},
		{
			name: "from existing requires",
			manifest: &deps.Project{
				Requires: map[deps.Dependency]deps.Requirement{
					dep: {Version: "v1.0.0"},
				},
			},
			wantVersion: "v1.0.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			direct, err := directRequirementsForImports(
				"project.ub",
				tc.manifest,
				imported,
				tc.projectLock,
				resolver,
				listTags,
				false,
			)
			require.NoError(t, err)
			assert.Equal(t, map[deps.Dependency]string{dep: tc.wantVersion}, direct)
		})
	}
}

func TestDirectRequirementsHonorsReplaceUnobinFlag(t *testing.T) {
	imported := map[deps.RemotePackage]bool{
		{URL: toolchain.UnobinModulePath, Subdir: "libraries/std"}: true,
	}
	manifest := &deps.Project{}
	_, err := directRequirementsForImports(
		"project.ub", manifest, imported, nil, nil, nil, false,
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "toolchain-versioned")

	direct, err := directRequirementsForImports(
		"project.ub", manifest, imported, nil, nil, nil, true,
	)
	require.NoError(t, err)
	require.Empty(t, direct)
}

func TestBlockedByNestedProjectUsesTypedError(t *testing.T) {
	rootFS := fstest.MapFS{
		"go.mod":        &fstest.MapFile{Data: []byte("module example.com/repo\n")},
		"nested/go.mod": &fstest.MapFile{Data: []byte("module example.com/repo/nested\n")},
		"nested/a.go":   &fstest.MapFile{Data: []byte("package nested\n")},
	}
	pkg := deps.RemotePackage{URL: "example.com/repo", Subdir: "nested"}
	owner := deps.PackageOwner{
		Project:       deps.ProjectID{URL: "example.com/repo"},
		PackageSubdir: "nested",
	}
	resolver := &fakeResolver{
		remotes: map[string]*resolve.Source{
			remoteSourceKey(pkg.URL, "nested", "v1.0.0"): {
				FS: rootFS, ProjectFS: rootFS,
			},
		},
	}

	blocked, err := blockedByNestedProject(owner, pkg, resolver, "v1.0.0")
	require.NoError(t, err)
	require.True(t, blocked)
}
