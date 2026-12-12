package compile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	projectpkg "github.com/cloudboss/unobin/pkg/project"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/stretchr/testify/require"
)

func TestParseFactorySyntaxSourceFixtures(t *testing.T) {
	ubtest.Run(t, "testdata/ub/parse-factory",
		func(name string, src []byte) (string, []string) {
			path := name + ".ub"
			if _, _, err := ParseFactorySyntaxSource(path, src); err != nil {
				return "", []string{err.Error()}
			}
			raw, err := lang.ParseSource(path, src)
			if err != nil {
				return "", []string{err.Error()}
			}
			body, err := lang.FormatWith(raw, lang.FormatOptions{WrapStrings: true})
			if err != nil {
				return "", []string{err.Error()}
			}
			return string(body), nil
		},
		ubtest.Idempotent(),
		ubtest.Repeat(5),
	)
}

type selectedUnobinGolden struct {
	Cases       []selectedUnobinCaseGolden `json:"cases"`
	TextOutput  string                     `json:"text-output"`
	Diagnostics []diagnostic.Diagnostic    `json:"diagnostics"`
}

type selectedUnobinCaseGolden struct {
	Name       string `json:"name"`
	ListOutput string `json:"list-output"`
	Expected   string `json:"expected"`
	Notice     string `json:"notice"`
	Error      string `json:"error"`
}

func TestCompileNoticesGolden(t *testing.T) {
	tests := []struct {
		name       string
		listOutput string
		expected   string
	}{
		{
			name:       "selected equals expected",
			listOutput: "v0.1.0\n",
			expected:   "v0.1.0",
		},
		{
			name:       "replaced module proceeds with a notice",
			listOutput: "v0.0.0 replaced\n",
			expected:   "v0.0.0",
		},
		{
			name:       "replaced module proceeds even when the version differs",
			listOutput: "v0.2.0 replaced\n",
			expected:   "v0.1.0",
		},
		{
			name:       "newer selection without replace is refused",
			listOutput: "v0.2.0\n",
			expected:   "v0.1.0",
		},
		{
			name:       "unreadable output is refused",
			listOutput: "",
			expected:   "v0.1.0",
		},
	}
	result := selectedUnobinGolden{}
	for _, tt := range tests {
		notice, err := decideSelectedUnobin(tt.listOutput, tt.expected)
		result.Cases = append(result.Cases, selectedUnobinCaseGolden{
			Name: tt.name, ListOutput: tt.listOutput, Expected: tt.expected,
			Notice: notice, Error: compileErrorString(err),
		})
	}

	reports := []diagnostic.Diagnostic{
		{
			Code: "unobin.compile.replaced-toolchain", Severity: diagnostic.SeverityInfo,
			Message: "the project replacement runs instead",
		},
		{
			Code: "unobin.compile.selected-toolchain", Severity: diagnostic.SeverityInfo,
			Message: "the selected replacement runs instead",
		},
		{
			Code: "unobin.compile.go-tool-output", Severity: diagnostic.SeverityInfo,
			Message: "go tool output\n",
		},
		{
			Code: "unobin.compile.built", Severity: diagnostic.SeverityInfo,
			Message: "Built factory v0.1.0 (content-revision abc123)",
		},
		{
			Code: "unobin.schema.extraction", Severity: diagnostic.SeverityWarning,
			Message: "import 'library': output type unavailable",
		},
	}
	var textOutput bytes.Buffer
	textReporter := compileTextReporter{out: &textOutput}
	collector := &diagnostic.Collector{}
	for _, report := range reports {
		textReporter.Report(report)
		collector.Report(report)
	}
	result.TextOutput = textOutput.String()
	result.Diagnostics = collector.Diagnostics()

	got, err := json.MarshalIndent(result, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	want, err := os.ReadFile("testdata/compile-notices.json")
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
}

func compileErrorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type failingResolver struct{}

func (failingResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	return nil, fmt.Errorf("unexpected remote fetch for %T", ref)
}

type staticSourceResolver struct {
	src *resolve.Source
}

func (r staticSourceResolver) Resolve(resolve.ImportRef) (*resolve.Source, error) {
	return r.src, nil
}

func TestWrapProjectLockSourcesRequiresUBProjectMarker(t *testing.T) {
	fsys := fstest.MapFS{
		"library.ub": &fstest.MapFile{Data: []byte("thing: resource {}\n")},
	}
	hash, err := deps.HashUBProject(fsys)
	require.NoError(t, err)
	projectLock := deps.NewProjectLock()
	projectLock.Deps["example.com/repo"] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindUB, Version: "v1.0.0", Commit: "c1", Hash: hash,
	}
	resolver := WrapProjectLockSources(
		staticSourceResolver{src: &resolve.Source{FS: fsys}}, projectLock,
	)

	_, err = resolver.Resolve(&resolve.RemoteImport{URL: "example.com/repo", Version: "v1.0.0"})

	require.Error(t, err)
	require.Contains(t, err.Error(), "expected UB project marker")
}

func TestWrapReplacesSubdirMatching(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout")
	library := filepath.Join(root, "library-c")
	for _, dir := range []string{
		filepath.Join(checkout, "library-c"),
		library,
		filepath.Join(library, "subpkg"),
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	emptyProject := []byte(ubtest.ReadValidFixture(
		t, "testdata/ub/wrap-replaces", "empty-project"))
	require.NoError(t, os.WriteFile(filepath.Join(checkout, deps.ProjectFileName),
		emptyProject, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(library, deps.ProjectFileName),
		emptyProject, 0o644))

	cases := []struct {
		name    string
		replace map[deps.Dependency]string
		ref     *resolve.RemoteImport
		want    string
	}{
		{
			name: "repository replacement appends subdir",
			replace: map[deps.Dependency]string{
				{URL: "example.com/repo"}: "./checkout",
			},
			ref:  &resolve.RemoteImport{URL: "example.com/repo", Subdir: "library-c"},
			want: filepath.Join(checkout, "library-c"),
		},
		{
			name: "exact subdir replacement uses local root",
			replace: map[deps.Dependency]string{
				{URL: "example.com/repo", Subdir: "library-c"}: "./library-c",
			},
			ref:  &resolve.RemoteImport{URL: "example.com/repo", Subdir: "library-c"},
			want: library,
		},
		{
			name: "exact subdir replacement appends child package",
			replace: map[deps.Dependency]string{
				{URL: "example.com/repo", Subdir: "library-c"}: "./library-c",
			},
			ref: &resolve.RemoteImport{
				URL: "example.com/repo", Subdir: "library-c/subpkg",
			},
			want: filepath.Join(library, "subpkg"),
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			resolver, err := WrapReplaces(failingResolver{}, root, "", tt.replace)
			require.NoError(t, err)

			src, err := resolver.Resolve(tt.ref)
			require.NoError(t, err)
			require.Equal(t, tt.want, src.Path)
		})
	}
}

func TestWrapReplacesRejectsPackageReplacementWithoutMarker(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "helloer"), 0o755))

	_, err := WrapReplaces(failingResolver{}, root, "", map[deps.Dependency]string{
		{URL: "example.com/repo", Subdir: "ub/helloer"}: "./helloer",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no project.ub or go.mod")
}

func TestSourceInputsUseProjectIDsForReplacements(t *testing.T) {
	project := &deps.Project{Replace: map[deps.Dependency]string{
		{URL: "example.com/repo"}:                      "./checkout",
		{URL: "example.com/repo", Subdir: "library-c"}: "./library-c",
	}}
	child := deps.Dependency{URL: "example.com/repo", Subdir: "library-c"}
	project.SetRequire(child, "v1.0.0", false)
	lock := deps.NewProjectLock()
	lock.ToolchainVersion = "v1.0.0"
	lock.Deps[child.String()] = &deps.ProjectLockDep{
		Kind: deps.ProjectLockKindGo, Version: "v0.1.0", Commit: "old",
	}
	data, err := deps.EncodeProjectLock(lock)
	require.NoError(t, err)
	fsys := fstest.MapFS{
		deps.ProjectFileName:     {Data: deps.EncodeProject(project)},
		deps.ProjectLockFileName: {Data: data},
	}
	inputs, err := deps.ReadSourceInputs(fsys, true, map[string]string{"example.com/go": "./go"})
	require.NoError(t, err)
	got, err := json.MarshalIndent(inputs.Versions, "", "  ")
	require.NoError(t, err)
	want := ubtest.ReadFixture(t, "testdata/replaced-versions.json")
	require.Equal(t, want, string(got)+"\n")
}

func TestAddProjectReplacesUsesResolvedGoPath(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout")
	library := filepath.Join(root, "library-c")
	for _, dir := range []string{
		filepath.Join(checkout, "library-c"),
		library,
		filepath.Join(library, "subpkg"),
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}

	replaces := map[string]string{}
	err := addProjectReplaces(replaces, root, map[deps.Dependency]string{
		{URL: "example.com/repo"}:                      "./checkout",
		{URL: "example.com/repo", Subdir: "library-c"}: "./library-c",
	}, map[string]string{
		"example.com/repo/other":            "v1.0.0",
		"example.com/repo/library-c":        "v1.0.0",
		"example.com/repo/library-c/subpkg": "v1.0.0",
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(checkout, "other"), replaces["example.com/repo/other"])
	require.Equal(t, library, replaces["example.com/repo/library-c"])
	require.Equal(t,
		filepath.Join(library, "subpkg"),
		replaces["example.com/repo/library-c/subpkg"])
}

func TestAddProjectReplacesHandlesRootV2Module(t *testing.T) {
	root := t.TempDir()
	rootV2 := filepath.Join(root, "lib-root-v2")
	subV2 := filepath.Join(root, "lib-sub-v2")
	require.NoError(t, os.MkdirAll(rootV2, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(subV2, "v2"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(rootV2, "go.mod"),
		[]byte("module example.com/rootlib/v2\n\ngo 1.26\n"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(subV2, "go.mod"),
		[]byte("module example.com/sublib\n\ngo 1.26\n"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(subV2, "v2", "go.mod"),
		[]byte("module example.com/sublib/v2\n\ngo 1.26\n"), 0o644,
	))

	replaces := map[string]string{}
	err := addProjectReplaces(replaces, root, map[deps.Dependency]string{
		{URL: "example.com/rootlib"}: "./lib-root-v2",
		{URL: "example.com/sublib"}:  "./lib-sub-v2",
	}, map[string]string{
		"example.com/rootlib/v2": "v2.0.0",
		"example.com/sublib/v2":  "v2.0.0",
	})
	require.NoError(t, err)
	require.Equal(t, rootV2, replaces["example.com/rootlib/v2"])
	require.Equal(t, filepath.Join(subV2, "v2"), replaces["example.com/sublib/v2"])
}

func TestGoModuleReplacesOverrideProjectAndNormalizePaths(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "proj-lib")
	cliDir := filepath.Join(root, "cli-lib")
	subDir := filepath.Join(root, "cli-sub")
	for _, dir := range []string{projDir, cliDir, subDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, "go.mod"),
			[]byte("module example.com/lib\n\ngo 1.26\n"), 0o644,
		))
	}

	cwd, err := os.Getwd()
	require.NoError(t, err)
	relCLI, err := filepath.Rel(cwd, cliDir)
	require.NoError(t, err)

	base, err := WrapReplaces(failingResolver{}, root, "", map[deps.Dependency]string{
		{URL: "example.com/lib"}: "./proj-lib",
	})
	require.NoError(t, err)

	wrapped, err := projectpkg.WrapGoModuleReplaces(base, map[string]string{
		"example.com/lib":     relCLI,
		"example.com/lib/sub": subDir,
	})
	require.NoError(t, err)

	src, err := wrapped.Resolve(&resolve.RemoteImport{URL: "example.com/lib"})
	require.NoError(t, err)
	require.Equal(t, cliDir, src.Path)

	replaces := map[string]string{}
	require.NoError(t, addProjectReplaces(replaces, root, map[deps.Dependency]string{
		{URL: "example.com/lib"}: "./proj-lib",
	}, map[string]string{"example.com/lib": "v1.0.0"}))
	require.NoError(t, mergeGoModuleReplaces(replaces, map[string]string{
		"example.com/lib": relCLI,
	}))
	require.Equal(t, cliDir, replaces["example.com/lib"])
}

func TestFormatBuildLDFlagsQuotesSpecialValues(t *testing.T) {
	got := formatBuildLDFlags("1.0.0 dev's", "rev 123", "v0.9.0")
	require.Contains(t, got, `-X 'main.factoryVersion=1.0.0 dev'"'"'s'`)
	require.Contains(t, got, `-X 'main.contentRevision=rev 123'`)
	require.Contains(t, got, `-X main.unobinVersion=v0.9.0`)
}
