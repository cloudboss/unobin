package codegen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/filechange"
)

func TestWriteSourceLaysOutFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stack-out")

	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"core": "github.com/cloudboss/unobin/pkg/libraries/core",
		},
	}, "1.26", "v0.10.0", map[string]string{
		"github.com/cloudboss/unobin/pkg/libraries/core": "v0.10.0",
	}, nil)
	require.NoError(t, err)

	mainBytes, err := os.ReadFile(filepath.Join(dir, "main.go"))
	require.NoError(t, err)
	require.Contains(t, string(mainBytes), `factoryName        = "demo"`)

	modBytes, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	lib := string(modBytes)
	require.Contains(t, lib, "module demo")
	require.Contains(t, lib, "go 1.26")
	require.Contains(t, lib, "github.com/cloudboss/unobin v0.10.0")
}

func TestWriteSourceSkipsInternalUnobinImports(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"core": "github.com/cloudboss/unobin/pkg/libraries/core",
		},
	}, "1.26", "v0.10.0", map[string]string{
		"github.com/cloudboss/unobin/pkg/libraries/core": "v0.10.0",
	}, nil)
	require.NoError(t, err)

	modBytes, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	lib := string(modBytes)
	require.NotContains(t, lib, "\tgithub.com/cloudboss/unobin/pkg/libraries/core",
		"internal unobin packages should not get their own require line")
}

func TestWriteSourceIncludesExternalImports(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"core": "github.com/cloudboss/unobin/pkg/libraries/core",
			"aws":  "github.com/cloudboss/unobin-libraries/aws",
		},
	}, "1.26", "v0.10.0", map[string]string{
		"github.com/cloudboss/unobin/pkg/libraries/core": "v0.10.0",
		"github.com/cloudboss/unobin-libraries/aws":      "v0.5.0",
	}, nil)
	require.NoError(t, err)

	modBytes, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	lib := string(modBytes)
	require.Contains(t, lib, "github.com/cloudboss/unobin-libraries/aws v0.5.0")
}

func TestWriteSourceUsesGoModulesForGoMod(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"fs": "example.com/lib/fs",
		},
		GoModules: map[string]string{
			"example.com/lib": "v1.2.3",
		},
	}, "1.26", "v0.10.0", nil, nil)
	require.NoError(t, err)

	modBytes, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	want := `module demo

go 1.26

require (
	github.com/cloudboss/unobin v0.10.0
	example.com/lib v1.2.3
)
`
	require.Equal(t, want, string(modBytes))
}

func TestWriteSourceRejectsMissingVersion(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"aws": "github.com/cloudboss/unobin-libraries/aws",
		},
	}, "1.26", "v0.10.0", map[string]string{}, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no version")
}

func TestWriteSourceRequiresGoVersion(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'",
		FactoryName: "demo",
		GoImports: map[string]string{
			"core": "github.com/cloudboss/unobin/pkg/libraries/core",
		},
	}, "", "v0.10.0", map[string]string{
		"github.com/cloudboss/unobin/pkg/libraries/core": "v0.10.0",
	}, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "goVersion")
}

func TestWriteSourceWritesReplaceDirectives(t *testing.T) {
	dir := t.TempDir()
	_, err := WriteSource(dir, Input{
		Body:        "description: 'x'\n",
		FactoryName: "demo",
		GoImports: map[string]string{
			"core": "github.com/cloudboss/unobin/pkg/libraries/core",
		},
	}, "1.26", "v0.10.0", map[string]string{
		"github.com/cloudboss/unobin/pkg/libraries/core": "v0.10.0",
	}, Replaces{
		"github.com/cloudboss/unobin": "/local/checkout/unobin",
	})
	require.NoError(t, err)

	modBytes, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	require.Contains(t, string(modBytes),
		"github.com/cloudboss/unobin => /local/checkout/unobin")
}

type writeSourceGolden struct {
	Cases []writeSourceCaseGolden `json:"cases"`
}

type writeSourceCaseGolden struct {
	Name    string              `json:"name"`
	Changes []filechange.Change `json:"changes"`
	Error   string              `json:"error"`
}

func TestWriteSourceChangesGolden(t *testing.T) {
	body := ubtest.ReadValidFixture(t, "testdata/ub/write-source", "minimal")
	result := writeSourceGolden{}
	dir := filepath.Join(t.TempDir(), "out")
	input := testMainInput(t, body, "demo")
	changes, err := writeSource(t, dir, input)
	result.Cases = append(result.Cases,
		writeSourceGoldenCase("created", dir, changes, err))
	changes, err = writeSource(t, dir, input)
	result.Cases = append(result.Cases,
		writeSourceGoldenCase("unchanged", dir, changes, err))
	input.FactoryName = "renamed"
	changes, err = writeSource(t, dir, input)
	result.Cases = append(result.Cases,
		writeSourceGoldenCase("updated", dir, changes, err))

	missingVersionDir := filepath.Join(t.TempDir(), "out")
	missingVersion := testMainInput(t, body, "missing-version")
	missingVersion.GoImports = map[string]string{"remote": "example.com/remote"}
	changes, err = WriteSource(
		missingVersionDir, missingVersion, "1.26", "v0.1.0", map[string]string{}, nil,
	)
	result.Cases = append(result.Cases, writeSourceGoldenCase(
		"render failure", missingVersionDir, changes, err,
	))

	blockedDir := filepath.Join(t.TempDir(), "out")
	require.NoError(t, os.MkdirAll(filepath.Join(blockedDir, "go.mod"), 0o755))
	changes, err = WriteSource(
		blockedDir, testMainInput(t, body, "blocked"),
		"1.26", "v0.1.0", map[string]string{}, nil,
	)
	result.Cases = append(result.Cases, writeSourceGoldenCase(
		"legacy output directory", blockedDir, changes, err,
	))

	got, err := json.MarshalIndent(result, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	want, err := os.ReadFile("testdata/write-source.json")
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
}

func TestWriteSourceManagesAssetSidecar(t *testing.T) {
	body := ubtest.ReadValidFixture(t, "testdata/ub/write-source", "minimal")
	dir := filepath.Join(t.TempDir(), "out")
	in := testMainInput(t, body, "demo")
	in.AssetBundle = []byte("first bundle")
	in.HasAssets = true
	in.RootAssetSetID = "sha256:root"

	changes, err := writeSource(t, dir, in)
	require.NoError(t, err)
	require.Equal(t, []filechange.Change{
		{Path: filepath.Join(dir, ".unobin-generated.json"), Action: filechange.ActionCreated},
		{Path: filepath.Join(dir, "factory.assets"), Action: filechange.ActionCreated},
		{Path: filepath.Join(dir, "go.mod"), Action: filechange.ActionCreated},
		{Path: filepath.Join(dir, "go.sum"), Action: filechange.ActionCreated},
		{Path: filepath.Join(dir, "main.go"), Action: filechange.ActionCreated},
	}, changes)
	info, err := os.Stat(filepath.Join(dir, "factory.assets"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	bundle, err := os.ReadFile(filepath.Join(dir, "factory.assets"))
	require.NoError(t, err)
	require.Equal(t, []byte("first bundle"), bundle)

	changes, err = writeSource(t, dir, in)
	require.NoError(t, err)
	require.Equal(t, []filechange.Change{
		{Path: filepath.Join(dir, ".unobin-generated.json"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "factory.assets"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "go.mod"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "go.sum"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "main.go"), Action: filechange.ActionUnchanged},
	}, changes)

	in.AssetBundle = []byte("second bundle")
	changes, err = writeSource(t, dir, in)
	require.NoError(t, err)
	require.Equal(t, []filechange.Change{
		{Path: filepath.Join(dir, ".unobin-generated.json"), Action: filechange.ActionUpdated},
		{Path: filepath.Join(dir, "factory.assets"), Action: filechange.ActionUpdated},
		{Path: filepath.Join(dir, "go.mod"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "go.sum"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "main.go"), Action: filechange.ActionUnchanged},
	}, changes)

	in.AssetBundle = nil
	in.HasAssets = false
	in.RootAssetSetID = ""
	changes, err = writeSource(t, dir, in)
	require.NoError(t, err)
	require.Equal(t, []filechange.Change{
		{Path: filepath.Join(dir, ".unobin-generated.json"), Action: filechange.ActionUpdated},
		{Path: filepath.Join(dir, "factory.assets"), Action: filechange.ActionRemoved},
		{Path: filepath.Join(dir, "go.mod"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "go.sum"), Action: filechange.ActionUnchanged},
		{Path: filepath.Join(dir, "main.go"), Action: filechange.ActionUpdated},
	}, changes)
	_, err = os.Stat(filepath.Join(dir, "factory.assets"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRenderGoModQuotesPathsWithSpaces(t *testing.T) {
	data, err := renderGoMod("demo", "1.26", "v0.1.0",
		map[string]string{"example.com/lib": "v1.0.0"},
		Replaces{"example.com/lib": "/tmp/my libs/lib"},
	)
	require.NoError(t, err)
	parsed, err := modfile.Parse("go.mod", data, nil)
	require.NoError(t, err)
	require.Len(t, parsed.Replace, 1)
	require.Equal(t, "/tmp/my libs/lib", parsed.Replace[0].New.Path)
}

func writeSource(
	t *testing.T,
	dir string,
	input Input,
) ([]filechange.Change, error) {
	t.Helper()
	return WriteSource(dir, input, "1.26", "v0.1.0", map[string]string{}, nil)
}

func writeSourceGoldenCase(
	name string,
	dir string,
	changes []filechange.Change,
	err error,
) writeSourceCaseGolden {
	for index := range changes {
		rel, relErr := filepath.Rel(dir, changes[index].Path)
		if relErr == nil {
			changes[index].Path = filepath.ToSlash(rel)
		}
	}
	message := ""
	if err != nil {
		message = strings.ReplaceAll(filepath.ToSlash(err.Error()), filepath.ToSlash(dir), "$OUT")
	}
	return writeSourceCaseGolden{Name: name, Changes: changes, Error: message}
}

func TestWriteSourceUBPackageFilenameAndMainGuard(t *testing.T) {
	body := ubtest.ReadValidFixture(t, "testdata/ub/write-source", "minimal")

	dir := t.TempDir()
	input := testMainInput(t, body, "demo")
	input.UBPackages = map[string][]byte{
		"main": []byte("// Code generated by unobin. DO NOT EDIT.\npackage main\n"),
	}
	_, err := writeSource(t, dir, input)
	require.ErrorContains(t, err, `invalid UB package ID "main"`)

	dir2 := t.TempDir()
	input2 := testMainInput(t, body, "demo")
	input2.UBPackages = map[string][]byte{
		"net":       []byte("// Code generated by unobin. DO NOT EDIT.\npackage net\n"),
		"my_test":   []byte("// Code generated by unobin. DO NOT EDIT.\npackage my_test\n"),
		"app_linux": []byte("// Code generated by unobin. DO NOT EDIT.\npackage app_linux\n"),
		"_9cats":    []byte("// Code generated by unobin. DO NOT EDIT.\npackage _9cats\n"),
	}
	_, err = writeSource(t, dir2, input2)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dir2, "internal", "net", "net.go"))
	require.FileExists(t, filepath.Join(dir2, "internal", "my_test", "library.go"))
	require.FileExists(t, filepath.Join(dir2, "internal", "app_linux", "library.go"))
	require.FileExists(t, filepath.Join(dir2, "internal", "_9cats", "library.go"))
}
