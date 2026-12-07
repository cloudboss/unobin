package root

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatPathListAndWritePreservesModeAndSkipsGit(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "ub", "fmt", "valid", "unformatted.ub"))
	require.NoError(t, err)

	dir := t.TempDir()
	file := filepath.Join(dir, "sample.ub")
	require.NoError(t, os.WriteFile(file, fixture, 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "ignored.ub"), fixture, 0o644))

	paths, err := expandFmtPaths([]string{dir})
	require.NoError(t, err)
	assert.Equal(t, []string{file}, paths)

	var out bytes.Buffer
	unchanged, err := formatPath(&out, file, &fmtConfig{list: true, write: true})
	require.NoError(t, err)
	assert.False(t, unchanged)
	assert.Equal(t, file+"\n", out.String())

	got, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "a: 1\n", string(got))

	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm())
}

func TestCompleteUTF8PrefixPreservesTextAfterMidStreamInvalidByte(t *testing.T) {
	raw := []byte{'o', 'k', 0xff, 'a', 'f', 't', 'e', 'r'}
	assert.Equal(t, raw, completeUTF8Prefix(raw))

	truncated := append([]byte("hello "), []byte("é")[:1]...)
	assert.Equal(t, []byte("hello "), completeUTF8Prefix(truncated))
}

func TestLSPCmdRejectsExtraArgs(t *testing.T) {
	cmd := NewLSPCmd()
	require.Error(t, cmd.Args(cmd, []string{"extra"}))
}
