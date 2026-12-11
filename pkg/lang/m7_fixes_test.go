package lang

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckBoundPreservesLargeInt64Precision(t *testing.T) {
	boundExpr := &NumberLit{Value: "9007199254740994", ParsedInt: 9007199254740994}
	err := checkBound("min", boundExpr, int64(9007199254740993), true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "below min 9007199254740994")

	require.NoError(t, checkBound("min", boundExpr, int64(9007199254740994), true))
}

func TestLevelElementTextRequiresBindingBoundary(t *testing.T) {
	binds := []EachBinding{
		{Name: "@r"},
		{Name: "@rules"},
	}
	var display FieldDisplay
	assert.Equal(t,
		"input.rules[0].items",
		levelElementText("@rules.value.items", binds, []string{"input.r[0]", "input.rules[0]"}, display),
	)
	// @r must not prefix-match @rules.
	onlyShort := []EachBinding{{Name: "@r"}}
	assert.Equal(t,
		"@rules.value.items",
		levelElementText("@rules.value.items", onlyShort, []string{"input.r[0]"}, display),
	)
}

func TestValidateRejectsDottedKeysAndNonBoolSensitive(t *testing.T) {
	block := &ObjectLit{
		Fields: []*Field{
			{
				Key:   FieldKey{Kind: FieldPath, Path: []string{"a", "b"}},
				Value: &ObjectLit{},
			},
			{
				Key: FieldKey{Kind: FieldIdent, Name: "secret"},
				Value: &ObjectLit{
					Fields: []*Field{
						{
							Key:   FieldKey{Kind: FieldIdent, Name: "type"},
							Value: &TypeAtomic{Name: "string"},
						},
						{
							Key:   FieldKey{Kind: FieldIdent, Name: "@sensitive"},
							Value: &StringLit{Value: "yes"},
						},
					},
				},
			},
		},
	}
	errs := ValidateInputDeclarations(block)
	require.Equal(t, 2, errs.Len())
	assert.Contains(t, errs.Error(), `dotted key "a.b"`)
	assert.Contains(t, errs.Error(), `@sensitive must be a boolean literal`)
}

func TestCheckStackLocalCyclesAvoidsFalseTaintAndShadowing(t *testing.T) {
	// a -> b -> a is a cycle; c -> a is not part of the cycle; d shadows local.
	block := &ObjectLit{
		Fields: []*Field{
			{
				Key: FieldKey{Kind: FieldIdent, Name: "a"},
				Value: &DotPath{
					Root:     &Ident{Name: "local"},
					Segments: []DotSegment{{Name: "b"}},
				},
			},
			{
				Key: FieldKey{Kind: FieldIdent, Name: "b"},
				Value: &DotPath{
					Root:     &Ident{Name: "local"},
					Segments: []DotSegment{{Name: "a"}},
				},
			},
			{
				Key: FieldKey{Kind: FieldIdent, Name: "c"},
				Value: &DotPath{
					Root:     &Ident{Name: "local"},
					Segments: []DotSegment{{Name: "a"}},
				},
			},
			{
				Key: FieldKey{Kind: FieldIdent, Name: "d"},
				Value: &Comprehension{
					Kind:   CompList,
					Names:  []string{"local"},
					Source: &ArrayLit{},
					Value: &DotPath{
						Root:     &Ident{Name: "local"},
						Segments: []DotSegment{{Name: "d"}},
					},
				},
			},
		},
	}
	errs := NewErrorList(0)
	checkStackLocalCycles(block, errs)
	require.Equal(t, 1, errs.Len())
	assert.Contains(t, errs.Error(), "local a is part of a cycle")
	assert.NotContains(t, errs.Error(), "local c")
	assert.NotContains(t, errs.Error(), "local d")
}
