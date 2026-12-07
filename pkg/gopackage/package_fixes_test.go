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
