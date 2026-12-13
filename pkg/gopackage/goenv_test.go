package gopackage

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func unsetTestEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
}

func TestCurrentContextReadsGOENVAndRespectsPrecedence(t *testing.T) {
	unsetTestEnv(
		t, "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOEXPERIMENT", "GOAMD64", "GOENV",
	)
	envFile := filepath.Join(t.TempDir(), "goenv")
	body := "# comment line\nGOFLAGS=-tags=special\nGOAMD64=v2\n" +
		"GOOS=linux\nGOARCH=amd64\nCGO_ENABLED=0\n"
	require.NoError(t, os.WriteFile(envFile, []byte(body), 0o600))
	t.Setenv("GOENV", envFile)

	fromFile, err := CurrentContext()
	require.NoError(t, err)
	assert.Equal(t, []string{"special"}, fromFile.Build.BuildTags)
	assert.Equal(t, "v2", fromFile.Architecture["GOAMD64"])
	assert.Contains(t, fromFile.Build.ToolTags, "amd64.v2")
	assert.False(t, fromFile.Build.CgoEnabled)

	// Process environment overrides GOENV.
	t.Setenv("GOFLAGS", "-tags=override")
	t.Setenv("GOAMD64", "v3")
	overridden, err := CurrentContext()
	require.NoError(t, err)
	assert.Equal(t, []string{"override"}, overridden.Build.BuildTags)
	assert.Equal(t, "v3", overridden.Architecture["GOAMD64"])
	assert.Contains(t, overridden.Build.ToolTags, "amd64.v3")
	assert.NotEqual(t, fromFile.Digest(), overridden.Digest())

	// Editing the GOENV file updates subsequent lookups.
	unsetTestEnv(t, "GOFLAGS", "GOAMD64")
	require.NoError(t, os.WriteFile(envFile, []byte("GOFLAGS=-tags=updated\nGOAMD64=v1\n"), 0o600))
	updated, err := CurrentContext()
	require.NoError(t, err)
	assert.Equal(t, []string{"updated"}, updated.Build.BuildTags)
	assert.Equal(t, "v1", updated.Architecture["GOAMD64"])
	assert.NotContains(t, updated.Build.ToolTags, "amd64.v2")
	assert.NotEqual(t, fromFile.Digest(), updated.Digest())

	// GOENV=off skips user config file.
	cfgRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cfgRoot, "go"), 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(cfgRoot, "go", "env"),
		[]byte("GOFLAGS=-tags=fromdefault\n"),
		0o600,
	))
	t.Setenv("XDG_CONFIG_HOME", cfgRoot)
	unsetTestEnv(t, "GOENV")
	fromDefault, err := CurrentContext()
	require.NoError(t, err)
	assert.Equal(t, []string{"fromdefault"}, fromDefault.Build.BuildTags)

	t.Setenv("GOENV", "off")
	disabled, err := CurrentContext()
	require.NoError(t, err)
	assert.Empty(t, disabled.Build.BuildTags)
}

func TestCurrentContextDefaultCgoEnabledMatchesHostCompiler(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux host compiler test")
	}
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("requires gcc in PATH")
	}
	unsetTestEnv(t, "GOOS", "GOARCH", "CGO_ENABLED", "CC", "GOFLAGS")
	t.Setenv("GOENV", "off")

	withCC, err := CurrentContext()
	require.NoError(t, err)
	assert.True(t, withCC.Build.CgoEnabled)

	// Cross-compile disables cgo by default.
	t.Setenv("GOOS", "windows")
	t.Setenv("GOARCH", "arm64")
	cross, err := CurrentContext()
	require.NoError(t, err)
	assert.False(t, cross.Build.CgoEnabled)

	// Missing C compiler disables cgo by default.
	unsetTestEnv(t, "GOOS", "GOARCH")
	t.Setenv("PATH", t.TempDir())
	noCC, err := CurrentContext()
	require.NoError(t, err)
	assert.False(t, noCC.Build.CgoEnabled)
}
