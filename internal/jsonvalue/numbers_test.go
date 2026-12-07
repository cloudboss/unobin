package jsonvalue

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoerceNumbers(t *testing.T) {
	input := map[string]any{
		"int":          json.Number("42"),
		"neg-int":      json.Number("-9223372036854775808"),
		"max-int":      json.Number("9223372036854775807"),
		"overflow-int": json.Number("9223372036854775808"),
		"neg-zero":     json.Number("-0"),
		"decimal":      json.Number("3.14"),
		"exp-lower":    json.Number("1e3"),
		"exp-upper":    json.Number("2.5E-1"),
		"bad-number":   json.Number("not-a-number"),
		"text":         "keep",
		"flag":         true,
		"nil":          nil,
		"nested": map[string]any{
			"count": json.Number("7"),
			"items": []any{
				json.Number("1"),
				json.Number("2.5"),
				map[string]any{"depth": json.Number("9")},
			},
		},
	}

	got := CoerceNumbers(input)
	assert.Equal(t, int64(42), input["int"])

	assert.Equal(t, int64(42), got["int"])
	assert.Equal(t, int64(math.MinInt64), got["neg-int"])
	assert.Equal(t, int64(math.MaxInt64), got["max-int"])
	assert.Equal(t, float64(9223372036854775808), got["overflow-int"])

	negZero, ok := got["neg-zero"].(float64)
	require.True(t, ok)
	assert.Equal(t, 0.0, negZero)
	assert.True(t, math.Signbit(negZero))

	assert.Equal(t, 3.14, got["decimal"])
	assert.Equal(t, 1000.0, got["exp-lower"])
	assert.Equal(t, 0.25, got["exp-upper"])
	assert.Equal(t, "not-a-number", got["bad-number"])
	assert.Equal(t, "keep", got["text"])
	assert.Equal(t, true, got["flag"])
	assert.Nil(t, got["nil"])

	nested := got["nested"].(map[string]any)
	assert.Equal(t, int64(7), nested["count"])
	items := nested["items"].([]any)
	assert.Equal(t, int64(1), items[0])
	assert.Equal(t, 2.5, items[1])
	assert.Equal(t, int64(9), items[2].(map[string]any)["depth"])
}

func TestCoerceNumbersNilMap(t *testing.T) {
	assert.Nil(t, CoerceNumbers(nil))
}
