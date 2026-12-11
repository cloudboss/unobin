package cfg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeHistoricalPlainStruct(t *testing.T) {
	type plainCfg struct {
		Region  string
		Retries int64
		Enabled bool
	}
	var dst plainCfg
	err := DecodeHistorical(&dst, map[string]any{
		"region":  "us-west-2",
		"retries": int64(3),
		"enabled": true,
	})
	require.NoError(t, err)
	assert.Equal(t, plainCfg{Region: "us-west-2", Retries: 3, Enabled: true}, dst)
}

func TestDecodeHistoricalWrappersPointersAndRemainder(t *testing.T) {
	type nestedCfg struct {
		Host String
		Port *Integer
	}
	type fullCfg struct {
		Name    String
		Count   Integer
		Ratio   Number
		Active  Boolean
		Empty   Null
		Dynamic Any
		Items   List[String]
		Labels  Map[String]
		Nested  Object[nestedCfg]
		Extra   map[string]any `ub:",remain"`
	}

	var dst fullCfg
	err := DecodeHistorical(&dst, map[string]any{
		"name":    "prod",
		"count":   int64(7),
		"ratio":   1.5,
		"active":  true,
		"empty":   nil,
		"dynamic": map[string]any{"k": "v"},
		"items":   []any{"a", "b"},
		"labels":  map[string]any{"env": "prod"},
		"nested": map[string]any{
			"host": "db.internal",
			"port": int64(5432),
		},
		"extra-key": "preserved",
	})
	require.NoError(t, err)
	assert.Equal(t, "prod", dst.Name.Value)
	assert.Equal(t, int64(7), dst.Count.Value)
	assert.Equal(t, 1.5, dst.Ratio.Value)
	assert.True(t, dst.Active.Value)
	assert.Equal(t, map[string]any{"k": "v"}, dst.Dynamic.Value)
	require.Len(t, dst.Items.Value, 2)
	assert.Equal(t, "a", dst.Items.Value[0].Value)
	assert.Equal(t, "b", dst.Items.Value[1].Value)
	assert.Equal(t, "prod", dst.Labels.Value["env"].Value)
	assert.Equal(t, "db.internal", dst.Nested.Value.Host.Value)
	require.NotNil(t, dst.Nested.Value.Port)
	assert.Equal(t, int64(5432), dst.Nested.Value.Port.Value)
	assert.Equal(t, map[string]any{"extra-key": "preserved"}, dst.Extra)
}

func TestDecodeHistoricalErrors(t *testing.T) {
	type Inner struct {
		Name String
	}
	type withEmbedded struct {
		Inner
		Region String
	}
	type strictCfg struct {
		Region String
		Empty  Null
	}

	require.Error(t, DecodeHistorical(nil, map[string]any{}))
	require.Error(t, DecodeHistorical(strictCfg{}, map[string]any{}))
	var nilPtr *strictCfg
	require.Error(t, DecodeHistorical(nilPtr, map[string]any{}))

	var strict strictCfg
	require.ErrorContains(t,
		DecodeHistorical(&strict, map[string]any{"unknown": "x"}),
		"unknown field")
	require.ErrorContains(t,
		DecodeHistorical(&strict, map[string]any{"empty": "not-null"}),
		"expected null")

	var emb withEmbedded
	require.ErrorContains(t,
		DecodeHistorical(&emb, map[string]any{"region": "us-east-1"}),
		"embedded field")
}
