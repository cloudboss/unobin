package asset

import (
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
