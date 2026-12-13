package jsonvalue

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type customJSONValue struct {
	label string
}

func (c customJSONValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.label)
}

func TestMarshalPreservesNumericKinds(t *testing.T) {
	large := math.Nextafter(1e18, math.Inf(1))
	negZero := math.Copysign(0, -1)

	in := map[string]any{
		"int":        int64(3),
		"min-int":    int64(math.MinInt64),
		"max-int":    int64(math.MaxInt64),
		"float-int":  float64(3),
		"float-zero": float64(0),
		"neg-zero":   negZero,
		"fraction":   3.5,
		"large":      large,
		"huge":       1e21,
		"tiny":       1e-7,
		"list":       []any{int64(3), float64(3), 3.5, large},
		"typed":      []float64{1, 2.5},
		"nested": map[string]any{
			"score": float64(10),
			"empty": map[string]any{},
		},
		"custom": customJSONValue{label: "ok"},
	}

	raw, err := Marshal(in)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"float-int":3.0`)
	assert.Contains(t, string(raw), `"float-zero":0.0`)
	assert.Contains(t, string(raw), `"neg-zero":-0.0`)
	assert.Contains(t, string(raw), `"int":3,`)
	assert.IsType(t, float64(0), in["float-int"], "caller map must not be mutated")

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded map[string]any
	require.NoError(t, dec.Decode(&decoded))
	CoerceNumbers(decoded)

	assert.Equal(t, int64(3), decoded["int"])
	assert.Equal(t, int64(math.MinInt64), decoded["min-int"])
	assert.Equal(t, int64(math.MaxInt64), decoded["max-int"])
	assert.Equal(t, float64(3), decoded["float-int"])
	assert.Equal(t, float64(0), decoded["float-zero"])
	gotNegZero, ok := decoded["neg-zero"].(float64)
	require.True(t, ok)
	assert.Equal(t, 0.0, gotNegZero)
	assert.True(t, math.Signbit(gotNegZero))
	assert.Equal(t, 3.5, decoded["fraction"])
	assert.Equal(t, large, decoded["large"])
	assert.Equal(t, 1e21, decoded["huge"])
	assert.Equal(t, 1e-7, decoded["tiny"])
	assert.Equal(t, []any{int64(3), float64(3), 3.5, large}, decoded["list"])
	assert.Equal(t, []any{float64(1), 2.5}, decoded["typed"])
	assert.Equal(t, map[string]any{"score": float64(10), "empty": map[string]any{}},
		decoded["nested"])
	assert.Equal(t, "ok", decoded["custom"])
}

func TestMarshalRejectsNonFiniteFloats(t *testing.T) {
	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), float32(math.NaN())} {
		_, err := Marshal(bad)
		assert.Error(t, err)
	}
}

func TestPrepareMapPreservesNilAndEmpty(t *testing.T) {
	assert.Nil(t, PrepareMap(nil))
	empty := map[string]any{}
	got := PrepareMap(empty)
	assert.NotNil(t, got)
	assert.Empty(t, got)
}
