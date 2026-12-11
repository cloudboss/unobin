package document

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeYAMLAllowsPrefixSubsliceAndEmptySlices(t *testing.T) {
	outer := make([]any, 2)
	outer[0] = "first"
	outer[1] = outer[:1]

	out, err := EncodeYAML(outer)
	require.NoError(t, err)
	assert.Contains(t, out, "- first")

	emptyNested := []any{[]any{}, []any{}}
	out, err = EncodeYAML(emptyNested)
	require.NoError(t, err)
	assert.Contains(t, out, "[]")

	cyclic := make([]any, 1)
	cyclic[0] = cyclic
	_, err = EncodeYAML(cyclic)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cycle")
}

func TestEncodeYAMLEnforcesStringByteBudget(t *testing.T) {
	half := strings.Repeat("a", maxBytes/2+1)
	_, err := EncodeYAML([]any{half, half})
	require.ErrorContains(t, err, "exceeds limits")
}
