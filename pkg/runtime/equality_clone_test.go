package runtime

import (
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMixedNumberComparison(t *testing.T) {
	var got strings.Builder
	for _, tc := range []struct {
		i int64
		f float64
	}{
		{9007199254740993, 9007199254740992},
		{-9007199254740993, -9007199254740992},
		{9007199254740992, 9007199254740992},
		{math.MaxInt64, 0x1p63}, {math.MinInt64, -0x1p63},
		{-1, -1.5}, {0, math.Copysign(0, -1)}, {1, math.NaN()}, {1, math.Inf(1)},
	} {
		order, ok := numericCmp(tc.i, tc.f)
		require.True(t, ok)
		reverse, ok := numericCmp(tc.f, tc.i)
		require.True(t, ok)
		unique, err := fnIsUnique([]any{tc.i, tc.f})
		require.NoError(t, err)
		back, err := fnIsUnique([]any{tc.f, tc.i})
		require.NoError(t, err)
		fmt.Fprintln(&got, tc.i, tc.f, order, reverse, evalEq(tc.i, tc.f), unique, back)
	}
	want, err := os.ReadFile("testdata/mixed-numbers.txt")
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func TestCloneValueEqualityAndChildScopeMergeEach(t *testing.T) {
	orig := []byte("hello")
	cloned := cloneValue(orig).([]byte)
	cloned[0] = 'X'
	assert.Equal(t, "hello", string(orig))

	assert.True(t, equalBytes([]byte{1, 2, 3}, []any{float64(1), uint8(2), int(3)}))
	assert.False(t, sameInputs(
		map[string]any{"data": []byte("abc")},
		map[string]any{"data": "YWJj"},
	))

	outerKey, err := newEvaluatedValue("ok")
	require.NoError(t, err)
	outerVal, err := newEvaluatedValue("ov")
	require.NoError(t, err)
	innerKey, err := newEvaluatedValue("k")
	require.NoError(t, err)
	innerVal, err := newEvaluatedValue("v")
	require.NoError(t, err)
	parent := &EvalContext{
		eachValues: map[string]evaluatedEntry{"@outer": {key: outerKey, value: outerVal}},
	}
	child := childScopeWithEach(parent, evaluatedEntry{key: innerKey, value: innerVal})
	assert.Contains(t, child.eachValues, "@outer")
	assert.Contains(t, child.eachValues, "@each")
	assert.NotContains(t, parent.eachValues, "@each")
}

type timeFieldStruct struct {
	When time.Time `ub:"when"`
}

type nestedRemainInner struct {
	Extra map[string]any `ub:",remain"`
}

type nestedRemainOuter struct {
	Inner nestedRemainInner `ub:"inner"`
}

func TestReplacementFieldTimeAndNestedRemain(t *testing.T) {
	schema, err := fieldValueSchema(reflect.TypeFor[timeFieldStruct](), map[reflect.Type]bool{})
	require.NoError(t, err)
	assert.NotEmpty(t, schema)

	t1 := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	t2 := t1.In(time.FixedZone("EST", -5*3600))
	assert.True(t, selectedFieldsEqual(
		timeFieldStruct{When: t1},
		timeFieldStruct{When: t2},
		[]int{0},
	))

	def := resolvedResourceDefinition[nestedRemainOuter, *struct{}, NoConfig]{}
	a := nestedRemainOuter{Inner: nestedRemainInner{Extra: nil}}
	b := nestedRemainOuter{Inner: nestedRemainInner{Extra: map[string]any{}}}
	eq, err := def.inputValuesEqual(
		a, b, reflect.ValueOf(a), reflect.ValueOf(b), nil, nil,
	)
	require.NoError(t, err)
	assert.True(t, eq)
}
