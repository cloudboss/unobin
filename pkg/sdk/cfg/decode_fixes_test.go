package cfg_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/sdk/cfg/validate"
)

func TestDecodeRemainderTypeMismatchReturnsError(t *testing.T) {
	type target struct {
		Name  string            `ub:"name"`
		Extra map[string]string `ub:",remain"`
	}
	reg := &cfg.ConfigurationType[*target]{New: func() *target { return &target{} }}
	_, err := cfg.Decode(reg, map[string]any{
		"name":  "ok",
		"count": int64(42),
	})
	require.Error(t, err)
}

func TestDecodeNumberInt32AndRejectsNonFinite(t *testing.T) {
	type target struct {
		Val cfg.Number
	}
	reg := &cfg.ConfigurationType[*target]{New: func() *target { return &target{} }}
	got, err := cfg.Decode(reg, map[string]any{"val": int32(7)})
	require.NoError(t, err)
	assert.Equal(t, float64(7), got.(*target).Val.Value)

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err := cfg.Decode(reg, map[string]any{"val": bad})
		assert.Error(t, err)
	}
}

func TestDecodeListClonesElementTemplatePointers(t *testing.T) {
	type item struct {
		Tag *cfg.String
	}
	type target struct {
		Items cfg.List[cfg.Object[item]]
	}
	reg := &cfg.ConfigurationType[*target]{
		New: func() *target {
			return &target{
				Items: cfg.List[cfg.Object[item]]{
					Element: cfg.Object[item]{
						Value: item{Tag: &cfg.String{Default: "def"}},
					},
				},
			}
		},
	}
	got, err := cfg.Decode(reg, map[string]any{
		"items": []any{
			map[string]any{"tag": "first"},
			map[string]any{"tag": "second"},
		},
	})
	require.NoError(t, err)
	items := got.(*target).Items.Value
	require.Len(t, items, 2)
	assert.Equal(t, "first", items[0].Value.Tag.Value)
	assert.Equal(t, "second", items[1].Value.Tag.Value)
}

func TestValidateNilGuards(t *testing.T) {
	assert.NoError(t, validate.All(nil).Check("x"))
	assert.NotPanics(t, func() { _ = validate.All(nil).Describe() })
	assert.Error(t, validate.Func("nil fn", nil).Check("x"))
}
