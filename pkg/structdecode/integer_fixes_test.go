package structdecode

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDecodeRejectsNonFiniteAndFloat32Overflow(t *testing.T) {
	type target struct {
		F64 float64 `ub:"f64"`
		F32 float32 `ub:"f32"`
	}
	cases := []struct {
		name  string
		input map[string]any
	}{
		{name: "nan f64", input: map[string]any{"f64": math.NaN()}},
		{name: "pos inf f64", input: map[string]any{"f64": math.Inf(1)}},
		{name: "neg inf f32", input: map[string]any{"f32": math.Inf(-1)}},
		{name: "overflow f32", input: map[string]any{"f32": float64(1e300)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst target
			err := Decode(&dst, tc.input)
			assert.Error(t, err)
		})
	}
}
