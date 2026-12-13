package compile

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildRevisionIgnoresSchedulingFlagsAndKeepsBuildTags(t *testing.T) {
	t.Setenv("CGO_ENABLED", "0")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")

	rev := func(flags string) string {
		t.Helper()
		t.Setenv("GOFLAGS", flags)
		inputs, err := readBuildInputs(goBin, dir)
		require.NoError(t, err)
		return inputs.Revision
	}

	plain := rev("")
	assert.Equal(t, plain, rev("-p=1"))
	assert.Equal(t, plain, rev("-p=2"))
	assert.Equal(t, plain, rev("--p=4"))

	tagged := rev("-tags=custom")
	assert.NotEqual(t, plain, tagged)
	assert.Equal(t, tagged, rev("-p=1 -tags=custom"))
	assert.Equal(t, tagged, rev("-tags=custom -p=2"))
}
