package ubtest

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDriver is a unobin-free stand-in used to exercise Run. A line beginning
// with "! " becomes a diagnostic (the text after it); "#" and blank lines are
// ignored; every other line is uppercased into the output.
func fakeDriver(_ string, src []byte) (string, []string) {
	var diags, kept []string
	for line := range strings.SplitSeq(strings.TrimRight(string(src), "\n"), "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "! "):
			diags = append(diags, strings.TrimPrefix(line, "! "))
		default:
			kept = append(kept, strings.ToUpper(line))
		}
	}
	var output string
	if len(kept) > 0 {
		output = strings.Join(kept, "\n") + "\n"
	}
	return output, diags
}

func TestReadFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one.ub")
	require.NoError(t, os.WriteFile(path, []byte("name: 'one'\n"), 0o644))
	require.Equal(t, "name: 'one'\n", ReadFixture(t, path))
}

func TestReadValidFixture(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid")
	require.NoError(t, os.MkdirAll(valid, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(valid, "one.ub"), []byte("name: 'one'\n"), 0o644))
	require.Equal(t, "name: 'one'\n", ReadValidFixture(t, dir, "one"))
}

func TestRequireInvalidFixtureGoldens(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid")
	valid := filepath.Join(dir, "valid")
	require.NoError(t, os.MkdirAll(invalid, 0o755))
	require.NoError(t, os.MkdirAll(valid, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(invalid, "bad.ub"), []byte("bad\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(invalid, "bad.ub.err"), []byte("bad\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(valid, "clean.ub"), []byte("clean\n"), 0o644))

	RequireInvalidFixtureGoldens(t, dir)
}

func TestRunExactGoldens(t *testing.T) {
	Run(t, "testdata/ub/exact", fakeDriver)
}

func TestRunSubstring(t *testing.T) {
	Run(t, "testdata/ub/substr", fakeDriver, Substring())
}

// fakeDriver uppercases its output, so feeding that output back is stable.
func TestRunIdempotent(t *testing.T) {
	Run(t, "testdata/ub/exact", fakeDriver, Idempotent())
}

func TestRunRepeat(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "testdata", "ub", "valid")
	require.NoError(t, os.MkdirAll(root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "clean.ub"), []byte("hello\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "clean.ub.out"), []byte("HELLO\n"), 0o644))

	runs := 0
	Run(t, filepath.Dir(root), func(name string, src []byte) (string, []string) {
		runs++
		return fakeDriver(name, src)
	}, Repeat(5))
	require.Equal(t, 5, runs)
}

func TestUpdateWritesAndRemovesGoldens(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "testdata", "ub")
	writeFixture := func(rel, content string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	writeFixture("invalid/boom.ub", "! boom\nkeep me")
	writeFixture("valid/quiet.ub", "# nothing happens\n")

	old := updateEnabled()
	require.NoError(t, flag.Set("update", "true"))
	t.Cleanup(func() { _ = flag.Set("update", strconv.FormatBool(old)) })
	Run(t, root, fakeDriver)

	errGolden, err := os.ReadFile(filepath.Join(root, "invalid", "boom.ub.err"))
	require.NoError(t, err)
	assert.Equal(t, "boom\n", string(errGolden))
	outGolden, err := os.ReadFile(filepath.Join(root, "invalid", "boom.ub.out"))
	require.NoError(t, err)
	assert.Equal(t, "KEEP ME\n", string(outGolden))

	// A clean fixture records no goldens.
	_, err = os.Stat(filepath.Join(root, "valid", "quiet.ub.err"))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(root, "valid", "quiet.ub.out"))
	assert.True(t, os.IsNotExist(err))

	// The recorded goldens now pass an ordinary run.
	require.NoError(t, flag.Set("update", "false"))
	Run(t, root, fakeDriver)
}

func TestDiscover(t *testing.T) {
	fixtures, err := discover("testdata/ub/exact")
	require.NoError(t, err)
	var names []string
	for _, fx := range fixtures {
		names = append(names, fx.name)
	}
	assert.Equal(t, []string{
		"invalid/one-error",
		"invalid/two-errors",
		"valid/clean",
		"valid/silent",
	}, names)
}

func TestDiscoverEmpty(t *testing.T) {
	fixtures, err := discover(t.TempDir())
	require.NoError(t, err)
	assert.Empty(t, fixtures)
}

func TestUBFixturesUseProjectLayout(t *testing.T) {
	root := repoRoot(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "_output") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".ub") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		for i, part := range parts {
			if part != "testdata" {
				continue
			}
			if !hasRequiredFixtureSegments(parts, i) {
				bad = append(bad, filepath.ToSlash(rel))
			}
			break
		}
		return nil
	})
	require.NoError(t, err)
	if len(bad) > 0 {
		t.Fatalf(".ub test fixtures must live under testdata/ub/.../(valid|invalid):\n%s",
			strings.Join(bad, "\n"))
	}
}

func hasRequiredFixtureSegments(parts []string, testdata int) bool {
	if isE2ECaseFixture(parts, testdata) {
		return true
	}
	if testdata+1 >= len(parts) || parts[testdata+1] != "ub" {
		return false
	}
	for _, part := range parts[testdata+2:] {
		if part == "valid" || part == "invalid" {
			return true
		}
	}
	return false
}

func isE2ECaseFixture(parts []string, testdata int) bool {
	if testdata < 2 || parts[testdata-2] != "tests" || parts[testdata-1] != "e2e" {
		return false
	}
	if testdata+1 >= len(parts) {
		return false
	}
	return parts[testdata+1] == "compiled-cases" || parts[testdata+1] == "source-cases"
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	_, err := os.Stat(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	return root
}

func TestFormatDiags(t *testing.T) {
	tests := []struct {
		name  string
		diags []string
		want  string
	}{
		{"none", nil, ""},
		{"one", []string{"a"}, "a"},
		{"many", []string{"a", "b", "c"}, "a\nb\nc"},
		{"hint in diag", []string{"msg\n  hint: x", "b"}, "msg\n  hint: x\nb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, formatDiags(tt.diags))
		})
	}
}

func TestNonEmptyLines(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"blank only", "\n  \n", nil},
		{"trims blanks", "a\n\nb\n", []string{"a", "b"}},
		{"keeps indent", "  a\nb", []string{"  a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, nonEmptyLines(tt.in))
		})
	}
}

func TestAppendNL(t *testing.T) {
	assert.Equal(t, "", appendNL(""))
	assert.Equal(t, "x\n", appendNL("x"))
	assert.Equal(t, "x\n", appendNL("x\n"))
}
