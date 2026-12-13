package goschema

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSourceIndexCacheTracksGOENVChanges(t *testing.T) {
	dir := filepath.Join("..", "gopackage", "testdata", "buildcontext")
	envFile := filepath.Join(t.TempDir(), "goenv")
	t.Setenv("GOENV", envFile)
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("GOFLAGS", "")
	require.NoError(t, os.Unsetenv("GOFLAGS"))

	cache := NewSourceIndexCache()
	readFeature := func() string {
		t.Helper()
		schema, _, warnings, err := cache.Read(dir)
		require.NoError(t, err)
		require.Empty(t, warnings)
		field := schema.DataSources["query"].Inputs["feature"]
		require.Len(t, field.Fields, 1)
		return field.Fields[0].Name
	}

	// File-only setting enables special tag.
	require.NoError(t, os.WriteFile(envFile, []byte("GOFLAGS=-tags=special\n"), 0o600))
	assert.Equal(t, "special", readFeature())

	// Editing the GOENV file invalidates the cache.
	require.NoError(t, os.WriteFile(envFile, []byte(""), 0o600))
	assert.Equal(t, "ordinary", readFeature())

	// Process environment overrides an empty GOENV file.
	t.Setenv("GOFLAGS", "-tags=special")
	assert.Equal(t, "special", readFeature())

	// Process environment overrides a non-empty GOENV file.
	require.NoError(t, os.WriteFile(envFile, []byte("GOFLAGS=-tags=special\n"), 0o600))
	t.Setenv("GOFLAGS", "-tags=other")
	assert.Equal(t, "ordinary", readFeature())
}
