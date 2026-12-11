package gopackage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCurrentContextParsesQuotedAndSpaceSeparatedGoFlags(t *testing.T) {
	t.Run("mid-token quoted tags", func(t *testing.T) {
		t.Setenv("GOFLAGS", `-tags='alpha beta'`)
		ctx, err := CurrentContext()
		require.NoError(t, err)
		assert.Equal(t, []string{"alpha", "beta"}, ctx.Build.BuildTags)
	})

	t.Run("space separated tags", func(t *testing.T) {
		t.Setenv("GOFLAGS", `-tags "gamma delta"`)
		ctx, err := CurrentContext()
		require.NoError(t, err)
		assert.Equal(t, []string{"gamma", "delta"}, ctx.Build.BuildTags)
	})
}

func TestPackageNameAndReadImportsMatchLoad(t *testing.T) {
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("GOFLAGS", "")

	ctx, err := CurrentContext()
	require.NoError(t, err)

	name, err := PackageName("testdata/buildcontext", ctx)
	require.NoError(t, err)
	assert.Equal(t, "buildcontext", name)

	loaded, err := Load("testdata/buildcontext", ctx)
	require.NoError(t, err)
	imported, err := ReadImports("testdata/buildcontext", ctx)
	require.NoError(t, err)
	assert.Equal(t, loaded.Name, imported.Name)
	require.Len(t, imported.Files, len(loaded.Files))
	for i := range loaded.Files {
		assert.Equal(t, loaded.Files[i].Name, imported.Files[i].Name)
		assert.Equal(t, loaded.Files[i].Active, imported.Files[i].Active)
		assert.Equal(t, loaded.Files[i].Source, imported.Files[i].Source)
		if loaded.Files[i].Active {
			require.NotNil(t, imported.Files[i].Syntax)
			assert.Len(t, imported.Files[i].Syntax.Imports, len(loaded.Files[i].Syntax.Imports))
		} else {
			assert.Nil(t, imported.Files[i].Syntax)
		}
	}
}

func TestCurrentContextIgnoresBareTokensInGoFlags(t *testing.T) {
	t.Setenv("GOFLAGS", "-ldflags race")
	ctx, err := CurrentContext()
	require.NoError(t, err)
	assert.NotContains(t, ctx.Build.BuildTags, "race")
}

func TestCurrentContextHonorsNoregabiExperiment(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	t.Setenv("GOEXPERIMENT", "noregabi")
	ctx, err := CurrentContext()
	require.NoError(t, err)
	assert.NotContains(t, ctx.Build.ToolTags, "goexperiment.regabiargs")
	assert.NotContains(t, ctx.Build.ToolTags, "goexperiment.regabiwrappers")
}
