package codegen

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/filechange"
)

func TestScaffoldFactory(t *testing.T) {
	t.Run("rejects empty output dir", func(t *testing.T) {
		_, err := ScaffoldFactory(ScaffoldInput{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--output must not be empty")
	})

	t.Run("creates factory and project with valid semver pin", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "my-factory")
		out, err := ScaffoldFactory(ScaffoldInput{
			OutDir:        outDir,
			UnobinVersion: "v0.4.2",
		})
		require.NoError(t, err)
		assert.Equal(t, outDir, out.OutDir)
		require.Len(t, out.Files, 2)

		_, err = os.Stat(filepath.Join(outDir, "factory.ub"))
		require.NoError(t, err)

		proj, err := deps.ReadProject(os.DirFS(outDir))
		require.NoError(t, err)
		assert.Equal(t, "v0.4.2", proj.UnobinVersion)
	})

	t.Run("omits non-semver unobin version and respects force", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "dev-factory")
		_, err := ScaffoldFactory(ScaffoldInput{
			OutDir:        outDir,
			UnobinVersion: "dev",
		})
		require.NoError(t, err)

		proj, err := deps.ReadProject(os.DirFS(outDir))
		require.NoError(t, err)
		assert.Empty(t, proj.UnobinVersion)

		_, err = ScaffoldFactory(ScaffoldInput{OutDir: outDir})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already exists")

		out, err := ScaffoldFactory(ScaffoldInput{OutDir: outDir, Force: true})
		require.NoError(t, err)
		require.Len(t, out.Files, 2)
		for _, ch := range out.Files {
			assert.Equal(t, filechange.ActionUnchanged, ch.Action)
		}
	})
}

func TestScaffoldLibrary(t *testing.T) {
	t.Run("rejects empty output dir", func(t *testing.T) {
		_, err := ScaffoldLibrary(ScaffoldInput{TypeName: "web-service"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--output must not be empty")
	})

	t.Run("creates composite file and respects force", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "my-lib")
		out, err := ScaffoldLibrary(ScaffoldInput{
			OutDir:   outDir,
			TypeName: "web-service",
		})
		require.NoError(t, err)
		assert.Equal(t, outDir, out.OutDir)
		require.Len(t, out.Files, 1)
		assert.Equal(t, filechange.ActionCreated, out.Files[0].Action)

		raw, err := os.ReadFile(filepath.Join(outDir, "web-service.ub"))
		require.NoError(t, err)
		assert.Contains(t, string(raw), "web-service:")

		_, err = ScaffoldLibrary(ScaffoldInput{OutDir: outDir, TypeName: "web-service"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already exists")

		out, err = ScaffoldLibrary(ScaffoldInput{
			OutDir:   outDir,
			TypeName: "web-service",
			Force:    true,
		})
		require.NoError(t, err)
		require.Len(t, out.Files, 1)
		assert.Equal(t, filechange.ActionUnchanged, out.Files[0].Action)
	})
}

func TestValidateUblibraryTypeName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{name: "simple valid", input: "service"},
		{name: "kebab valid", input: "web-service-2"},
		{name: "empty", input: "", wantErr: "must not be empty"},
		{name: "forward slash", input: "dir/service", wantErr: "must be a file name"},
		{name: "backslash", input: `dir\service`, wantErr: "must be a file name"},
		{name: "reserved filename", input: "factory", wantErr: "is reserved"},
		{name: "reserved keyword", input: "for", wantErr: "is reserved"},
		{name: "leading digit", input: "1service", wantErr: "kebab-case identifier"},
		{name: "trailing dash", input: "service-", wantErr: "kebab-case identifier"},
		{name: "double dash", input: "web--service", wantErr: "kebab-case identifier"},
		{name: "underscore", input: "web_service", wantErr: "kebab-case identifier"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateUblibraryTypeName(tt.input)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
