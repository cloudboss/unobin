package compile

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildInputsTrackTransitiveLocalCIncludes(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("requires a C compiler")
	}
	t.Setenv("CGO_ENABLED", "1")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	native := filepath.Join(root, "library", "native")

	require.NoError(t, os.WriteFile(
		filepath.Join(native, "detail.h"),
		[]byte("#include \"mid.def\"\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(native, "mid.def"),
		[]byte("#include \"leaf.table\"\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(native, "leaf.table"),
		[]byte("#define NATIVE_VALUE 65\n"),
		0o644,
	))

	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	require.NoError(t, before.verify(goBin, dir))

	// Control: unrelated build-excluded Go file in the same cgo module does not
	// change the revision.
	ignoredPath := filepath.Join(root, "library", "ignored.go")
	ignoredOrig, err := os.ReadFile(ignoredPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		ignoredPath, append(ignoredOrig, []byte("\n// ignored\n")...), 0o644,
	))
	stillSame, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	assert.Equal(t, before.Revision, stillSame.Revision)

	// Changing the transitively included non-header file updates the revision
	// and fails post-build verification.
	require.NoError(t, os.WriteFile(
		filepath.Join(native, "leaf.table"),
		[]byte("#define NATIVE_VALUE 66\n"),
		0o644,
	))
	after, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	assert.NotEqual(t, before.Revision, after.Revision)
	assert.ErrorContains(t, before.verify(goBin, dir), "changed during compilation")
}

func TestBuildInputsHandleLocalCIncludeCycles(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	native := filepath.Join(root, "library", "native")

	detailBody := "#ifndef DETAIL_H\n#define DETAIL_H\n" +
		"#include \"cycle.inc\"\n#define NATIVE_VALUE 65\n#endif\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(native, "detail.h"),
		[]byte(detailBody),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(native, "cycle.inc"),
		[]byte("#include \"detail.h\"\n"),
		0o644,
	))

	inputs, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	assert.NoError(t, inputs.verify(goBin, dir))
}
