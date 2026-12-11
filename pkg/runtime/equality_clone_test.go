package runtime

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
)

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

	parent := &EvalContext{
		Each: map[string]lang.EachValue{"@outer": {Key: "ok", Value: "ov"}},
	}
	child := childScopeWithEach(parent, "k", "v")
	assert.Contains(t, child.Each, "@outer")
	assert.Contains(t, child.Each, "@each")
	assert.NotContains(t, parent.Each, "@each")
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
