package runtime

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
)

func TestEvalAndCoreFnEdgeCases(t *testing.T) {
	_, err := arithInt("/", math.MinInt64, -1)
	require.Error(t, err)

	rem, err := fnRemainder(int64(math.MinInt64), int64(-1))
	require.NoError(t, err)
	assert.Equal(t, int64(0), rem)

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e30, -1e30} {
		_, err := fnToInteger(bad)
		assert.Error(t, err, "to-integer(%v) must fail", bad)
	}

	for _, bad := range []string{"NaN", "Inf", "+Inf", "-Inf"} {
		_, err := fnToNumber(bad)
		assert.Error(t, err, "to-number(%q) must fail", bad)
	}

	_, err = fnRange(1_000_000_000)
	require.Error(t, err)

	expr, err := lang.ParseExpr("<expr>", []byte("{a: 1} + 2"))
	require.NoError(t, err)
	_, err = Eval(expr, &EvalContext{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "object")
	assert.NotContains(t, err.Error(), "null")
}

func TestApplyBindingsMergesEach(t *testing.T) {
	ctx := &EvalContext{
		Each: map[string]lang.EachValue{
			"@outer": {Key: "ok", Value: "ov"},
		},
	}
	ApplyBindings(ctx, []lang.EachBinding{{Name: "@inner", Key: "ik", Value: "iv"}})
	assert.Contains(t, ctx.Each, "@outer")
	assert.Contains(t, ctx.Each, "@inner")
}

func TestApplyCompositeInputDefaultsNilBodyGuard(t *testing.T) {
	n := &Node{Address: "resource.comp"}
	val, err := newEvaluatedValue(map[string]any{})
	require.NoError(t, err)
	assert.NoError(t, applyCompositeInputDefaults(n, val))
}
