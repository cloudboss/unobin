package e2etest

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func TestGoldenUpdateWritesOutputs(t *testing.T) {
	withUpdate(t, true)
	dir := t.TempDir()
	cmd := Command{
		Name:   "plan",
		Stdout: "want/plan.stdout",
		Stderr: "want/plan.stderr",
	}
	result := CommandResult{
		Stdout: "plan output\n",
		Stderr: "plan notes\n",
	}
	files := []FileCheck{{Path: "work/events.ndjson", Want: "want/events.ndjson"}}

	require.NoError(t, compareCommandGoldens(dir, cmd, result, updateEnabled()))
	require.NoError(t, compareFileGoldens(dir, files, map[string]string{
		"work/events.ndjson": "event\n",
	}, updateEnabled()))

	assertFileContent(t, filepath.Join(dir, "want/plan.stdout"), "plan output\n")
	assertFileContent(t, filepath.Join(dir, "want/plan.stderr"), "plan notes\n")
	assertFileContent(t, filepath.Join(dir, "want/events.ndjson"), "event\n")
}

func TestGoldenUpdateRemovesEmptyOutputs(t *testing.T) {
	withUpdate(t, true)
	dir := t.TempDir()
	for _, rel := range []string{
		"want/validate.stdout",
		"want/validate.stderr",
		"want/events.ndjson",
	} {
		path := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o644))
	}

	cmd := Command{
		Name:   "validate",
		Stdout: "want/validate.stdout",
		Stderr: "want/validate.stderr",
	}
	files := []FileCheck{{Path: "work/events.ndjson", Want: "want/events.ndjson"}}

	require.NoError(t, compareCommandGoldens(dir, cmd, CommandResult{}, updateEnabled()))
	require.NoError(t, compareFileGoldens(dir, files, map[string]string{
		"work/events.ndjson": "",
	}, updateEnabled()))

	assert.NoFileExists(t, filepath.Join(dir, "want/validate.stdout"))
	assert.NoFileExists(t, filepath.Join(dir, "want/validate.stderr"))
	assert.NoFileExists(t, filepath.Join(dir, "want/events.ndjson"))
}

func TestGoldenCompareRequiresWholeContent(t *testing.T) {
	withUpdate(t, false)
	dir := t.TempDir()
	path := filepath.Join(dir, "want/stdout")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("hello\nold\n"), 0o644))

	err := compareTextGolden(path, "hello\nnew\n", updateEnabled())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "differs from golden")
	assert.Contains(t, err.Error(), "--- golden")
	assert.Contains(t, err.Error(), "+++ actual")
	assert.Contains(t, err.Error(), "-old")
	assert.Contains(t, err.Error(), "+new")
}

func TestCompareCommandResultsCatchesChangedSecondRun(t *testing.T) {
	err := compareCommandResults(
		CommandResult{Stdout: "first\n", ExitCode: 0},
		CommandResult{Stdout: "second\n", ExitCode: 0},
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "stdout is not deterministic")
}

func TestUpdateFlagCoexistsWithUBTest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.txt")
	require.NoError(t, os.WriteFile(path, []byte("ok"), 0o644))
	require.Equal(t, "ok", ubtest.ReadFixture(t, path))
	require.NotNil(t, flag.Lookup("update"))
}

func withUpdate(t *testing.T, value bool) {
	t.Helper()
	old := updateEnabled()
	require.NoError(t, flag.Set("update", strconv.FormatBool(value)))
	t.Cleanup(func() { _ = flag.Set("update", strconv.FormatBool(old)) })
}

func assertFileContent(t *testing.T, path string, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}
