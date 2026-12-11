package filechange

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFileUpdatesModeWhenContentUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.sh")
	body := []byte("#!/bin/sh\necho hi\n")

	change, err := WriteFile(path, body, 0o644)
	require.NoError(t, err)
	assert.Equal(t, ActionCreated, change.Action)

	change, err = WriteFile(path, body, 0o755)
	require.NoError(t, err)
	assert.Equal(t, ActionUpdated, change.Action)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func TestPublishFileActions(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "factory")

	stage := func(body []byte, mode os.FileMode) string {
		f, err := os.CreateTemp(dir, ".stage-*")
		require.NoError(t, err)
		_, err = f.Write(body)
		require.NoError(t, err)
		require.NoError(t, f.Chmod(mode))
		require.NoError(t, f.Close())
		t.Cleanup(func() { _ = os.Remove(f.Name()) })
		return f.Name()
	}

	change, err := PublishFile(stage([]byte("abcd"), 0o755), dest)
	require.NoError(t, err)
	assert.Equal(t, Change{Path: dest, Action: ActionCreated}, change)

	change, err = PublishFile(stage([]byte("abcd"), 0o755), dest)
	require.NoError(t, err)
	assert.Equal(t, Change{Path: dest, Action: ActionUnchanged}, change)

	change, err = PublishFile(stage([]byte("abce"), 0o755), dest)
	require.NoError(t, err)
	assert.Equal(t, Change{Path: dest, Action: ActionUpdated}, change)
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, []byte("abce"), got)

	change, err = PublishFile(stage([]byte("abce"), 0o644), dest)
	require.NoError(t, err)
	assert.Equal(t, Change{Path: dest, Action: ActionUpdated}, change)
	info, err := os.Stat(dest)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())

	change, err = PublishFile(stage([]byte("longer-binary"), 0o755), dest)
	require.NoError(t, err)
	assert.Equal(t, Change{Path: dest, Action: ActionUpdated}, change)
	got, err = os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, []byte("longer-binary"), got)
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestReadersEqualPropagatesReadErrors(t *testing.T) {
	boom := errors.New("disk read error")
	equal, err := readersEqual(errReader{err: boom}, bytes.NewReader([]byte("hello")))
	require.ErrorIs(t, err, boom)
	assert.False(t, equal)

	equal, err = readersEqual(bytes.NewReader([]byte("hello")), errReader{err: boom})
	require.ErrorIs(t, err, boom)
	assert.False(t, equal)
}
