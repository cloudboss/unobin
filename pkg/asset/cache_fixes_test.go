package asset

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadPayloadBindsPayloadNameToReferenceKind(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "content.bin"), []byte("data"), 0o444))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "file"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file", "a.txt"), []byte("data"), 0o444))

	_, err := readCompletedValue(dir, completion{
		ReferenceKind: ReferenceKindPath,
		Payload:       "content.bin",
	}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid payload")

	_, err = readCompletedValue(dir, completion{
		ReferenceKind: ReferenceKindContent,
		Payload:       "file/a.txt",
	}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid payload")
}

func TestCacheRedactErrorAndReadOnlyTreeCleanup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "secret-cache")
	cache, err := NewCache(nil, root)
	require.NoError(t, err)
	cache.HideRootInErrors()

	redacted := cache.redactError(errors.New("open " + filepath.Join(root, "v1") + ": denied"))
	require.Error(t, redacted)
	assert.NotContains(t, redacted.Error(), root)
	assert.Contains(t, redacted.Error(), "secret-cache")

	tempDir := filepath.Join(t.TempDir(), "ro-tree")
	subDir := filepath.Join(tempDir, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "file.txt"), []byte("hi"), 0o444))
	require.NoError(t, os.Chmod(subDir, 0o555))
	require.NoError(t, os.Chmod(tempDir, 0o555))
	removeTempDir(tempDir)
	assert.NoDirExists(t, tempDir)
}

func TestReadZipFileRejectsOversizedDeclaredMember(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("small.txt")
	require.NoError(t, err)
	_, err = w.Write([]byte("hello"))
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)
	zr.File[0].UncompressedSize64 = maxZipMemberBytes + 1
	_, err = readZipFile(zr.File[0])
	require.ErrorContains(t, err, "exceeds")
}
