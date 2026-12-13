package state

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshotKeepsFloatAndIntegerKinds(t *testing.T) {
	large := math.Nextafter(1e18, math.Inf(1))
	negZero := math.Copysign(0, -1)
	values := map[string]any{
		"int":    int64(3),
		"score":  float64(3),
		"zero":   float64(0),
		"neg":    negZero,
		"series": []any{int64(3), 3.0, 3.5, large},
	}

	before := sampleSnapshot()
	config, err := ProjectPublicMap(values)
	require.NoError(t, err)
	before.Entries[0].Configuration = config
	before.Entries[0].Inputs = values
	before.Entries[0].Outputs = values
	before.Outputs = values

	body, err := EncodeSnapshot(before)
	require.NoError(t, err)
	after, err := DecodeSnapshot(body)
	require.NoError(t, err)

	restored, err := after.Entries[0].Configuration.PublicMap()
	require.NoError(t, err)
	assert.Equal(t, values, restored)
	assert.Equal(t, values, after.Entries[0].Inputs)
	assert.Equal(t, values, after.Entries[0].Outputs)
	assert.Equal(t, values, after.Outputs)
	assert.True(t, math.Signbit(after.Outputs["neg"].(float64)))
}
