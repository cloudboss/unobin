package e2e

import (
	"bytes"
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/cmd/unobin/root"
	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/compile"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

type exampleCompileConfig struct {
	skip string
}

type exampleSourceRoot struct {
	name string
	path string
}

var exampleCompileCases = map[string]exampleCompileConfig{
	"awscfg": {},
	"gcpcfg": {},
	"comprehensions": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"constraints": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"for-each": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"hello": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"hello-library": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"hello-nested-library": {
		skip: "uses github.com/cloudboss/unobin-libraries-scratch without a local replacement",
	},
	"locals": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"optionals": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"payloads": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"splat": {
		skip: "uses github.com/cloudboss/unobin-library-std without a local replacement",
	},
	"state-bootstrap": {},
}

func TestExampleSourceRoots(t *testing.T) {
	repoRoot := e2eRepoRoot(t)
	examples, err := discoverExampleSourceRoots(repoRoot)
	require.NoError(t, err)
	require.NotEmpty(t, examples)

	seen := make(map[string]bool, len(examples))
	for _, example := range examples {
		seen[example.name] = true
		cfg, ok := exampleCompileCases[example.name]
		require.True(t, ok, "%s needs an example compile config", example.name)
		t.Run(example.name, func(t *testing.T) {
			t.Parallel()
			validateExampleSyntax(t, example.path)
			if cfg.skip != "" && os.Getenv("UNOBIN_TEST_EXAMPLES") == "" {
				t.Skip(cfg.skip)
			}
			if testing.Short() {
				t.Skip("skipped: builds example factory")
			}
			compileExampleSourceRoot(t, repoRoot, example)
		})
	}
	for name := range exampleCompileCases {
		require.True(t, seen[name], "%s is configured but no source root exists", name)
	}
}

func TestFirstFactoryGuideCompiles(t *testing.T) {
	if os.Getenv("UNOBIN_TEST_EXAMPLES") == "" {
		t.Skip("set UNOBIN_TEST_EXAMPLES=1 to run networked guide build")
	}
	repo := e2eRepoRoot(t)
	path := filepath.Join(repo, "docs", "getting-started", "first-factory.md")
	text := ubtest.ReadFixture(t, path)
	blocks := strings.Split(text, "```")
	require.GreaterOrEqual(t, len(blocks), 7)
	source := strings.TrimSpace(blocks[3]) + "\n"
	dependency := strings.Fields(blocks[5])
	require.Len(t, dependency, 4)
	require.Equal(t, []string{"unobin", "deps", "get"}, dependency[:3])

	t.Chdir(t.TempDir())
	run := func(args ...string) {
		t.Helper()
		cmd := root.NewRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute(), "%v\n%s", args, out.String())
	}
	run("generate", "factory", "-o", "appdeploy")
	t.Chdir("appdeploy")
	require.NoError(t, os.WriteFile("factory.ub", []byte(source), 0o644))
	run("deps", "get", dependency[3], "--replace-unobin", repo)
	run(
		"compile", "-o", "./build", "--build",
		"--library-path", "github.com/example/appdeploy",
		"--replace-unobin", repo,
	)
	require.FileExists(t, filepath.Join("build", "appdeploy"))
}

func discoverExampleSourceRoots(repoRoot string) ([]exampleSourceRoot, error) {
	examplesDir := filepath.Join(repoRoot, "examples")
	var examples []exampleSourceRoot
	err := filepath.WalkDir(examplesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != examplesDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "factory.ub" {
			return nil
		}
		dir := filepath.Dir(path)
		rel, err := filepath.Rel(examplesDir, dir)
		if err != nil {
			return err
		}
		examples = append(examples, exampleSourceRoot{
			name: filepath.ToSlash(rel),
			path: dir,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(examples, func(a, b exampleSourceRoot) int {
		return cmp.Compare(a.name, b.name)
	})
	return examples, nil
}

func validateExampleSyntax(t *testing.T, dir string) {
	t.Helper()
	var ubFiles []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(d.Name()) == ".ub" {
			ubFiles = append(ubFiles, path)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, ubFiles)

	for _, path := range ubFiles {
		src, err := os.ReadFile(path)
		require.NoError(t, err, path)
		raw, err := lang.ParseSource(path, src)
		require.NoError(t, err, path)
		lowered, err := syntax.LowerParsedSource(path, src, raw)
		require.NoError(t, err, path)
		verrs := syntax.ValidateFile(lowered)
		require.Equal(t, 0, verrs.Len(), "%s: %v", path, verrs.Err())
	}
}

func compileExampleSourceRoot(t *testing.T, repoRoot string, example exampleSourceRoot) {
	t.Helper()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := compile.Run(compile.Options{
		FactoryPath:   example.path,
		OutDir:        t.TempDir(),
		StackName:     example.name,
		LibraryPath:   "github.com/cloudboss/unobin//examples/" + example.name,
		GoVersion:     compile.GoMajorMinor(),
		Version:       "v0.0.0",
		CLIVersion:    "dev",
		ReplaceUnobin: repoRoot,
		Build:         true,
		Stdout:        &stdout,
		Stderr:        &stderr,
	})
	if err != nil {
		t.Fatalf("compile %s: %v\nstdout:\n%s\nstderr:\n%s",
			example.name,
			err,
			stdout.String(),
			stderr.String(),
		)
	}
}

func e2eRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			require.NoError(t, fmt.Errorf("cannot locate repo root"))
		}
		wd = parent
	}
}
