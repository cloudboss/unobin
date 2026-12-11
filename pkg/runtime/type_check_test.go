package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestRuntimeTypeChecksCoverAllTypes(t *testing.T) {
	assert.Error(t, checkConfigValue(typecheck.TAssetPath(), int64(42)))
	assert.Error(t, checkConfigValue(typecheck.TBytes(), int64(42)))

	opts := optionalInputPaths{}
	assert.NoError(t, opts.checkContents(
		typecheck.TUnion([]typecheck.Type{typecheck.TString(), typecheck.TInteger()}),
		int64(7),
		"input.u",
	))
	assert.NoError(t, opts.checkField(typecheck.TNull(), nil, true, "input.n"))
	assert.NoError(t, opts.checkContents(
		typecheck.TLibraryConfig("example.com/lib", "", "", []typecheck.ObjectField{
			{Name: "region", Type: typecheck.TString()},
		}, false),
		map[string]any{"region": "us-east-1"},
		"input.cfg",
	))
}
