package runtime

import (
	"context"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

func TestEvaluateErrorsOnOOBListAndMissingInputMapKey(t *testing.T) {
	scope := &EvalContext{
		Inputs: map[string]any{
			"names": []any{"a", "b"},
			"tags":  map[string]any{"env": "dev"},
		},
	}

	oobExpr := &lang.DotPath{
		Root: &lang.Ident{Name: "input"},
		Segments: []lang.DotSegment{
			{Name: "names"},
			{Index: &lang.NumberLit{Value: "5", ParsedInt: 5}},
		},
	}
	_, err := evaluate(oobExpr, scope)
	require.ErrorIs(t, err, ErrEvalNotFound)

	missingKeyExpr := &lang.DotPath{
		Root: &lang.Ident{Name: "input"},
		Segments: []lang.DotSegment{
			{Name: "tags"},
			{Index: &lang.StringLit{Value: "missing"}},
		},
	}
	_, err = evaluate(missingKeyExpr, scope)
	require.ErrorIs(t, err, ErrEvalNotFound)
}

func TestToEvalValueRecursesIntoNestedSlicesAndMaps(t *testing.T) {
	nestedSlice := []any{[]string{"a", "b"}}
	gotSlice := toEvalValue(reflect.ValueOf(nestedSlice))
	assert.Equal(t, []any{[]any{"a", "b"}}, gotSlice)

	nestedMap := map[string]any{
		"tags": map[string]string{"k": "v"},
		"list": []int64{1, 2},
	}
	gotMap := toEvalValue(reflect.ValueOf(nestedMap))
	assert.Equal(t, map[string]any{
		"tags": map[string]any{"k": "v"},
		"list": []any{int64(1), int64(2)},
	}, gotMap)
}

type nestedPtrNet struct {
	CIDR string
}

type nestedPtrResource struct {
	Net  *nestedPtrNet
	When time.Time
	Addr netip.Addr
}

type nestedPtrOutput struct {
	Net *nestedPtrNet
}

func (r *nestedPtrResource) Create(context.Context, any) (*nestedPtrOutput, error) {
	return &nestedPtrOutput{}, nil
}

func (r *nestedPtrResource) Read(
	context.Context, any, Prior[nestedPtrResource, *nestedPtrOutput, any],
) (*nestedPtrOutput, error) {
	return &nestedPtrOutput{}, nil
}

func (r *nestedPtrResource) Update(
	context.Context, any, Prior[nestedPtrResource, *nestedPtrOutput, any],
) (*nestedPtrOutput, error) {
	return &nestedPtrOutput{}, nil
}

func (r *nestedPtrResource) Delete(
	context.Context, any, Prior[nestedPtrResource, *nestedPtrOutput, any],
) error {
	return nil
}

func TestReplaceWhenAndDriftHandleNilPointerParentTransition(t *testing.T) {
	cidrInput := InputField(func(in *nestedPtrResource) *string {
		if in.Net == nil {
			in.Net = &nestedPtrNet{}
		}
		return &in.Net.CIDR
	})
	cidrOutput := OutputField(func(out *nestedPtrOutput) *string {
		if out.Net == nil {
			out.Net = &nestedPtrNet{}
		}
		return &out.Net.CIDR
	})
	def, err := resolveResourceDefinition(ResourceDefinition[
		nestedPtrResource, *nestedPtrOutput, any,
	]{
		SchemaVersion: 1,
		StableID: func(_ nestedPtrResource, _ *nestedPtrOutput) (string, error) {
			return "id-1", nil
		},
		Replace: Replacement[nestedPtrResource, *nestedPtrOutput, any]{
			Rules: []ReplacementRule[nestedPtrResource]{
				ReplaceWhen(cidrInput, func(prior, desired string) bool {
					return prior != desired
				}),
			},
			Drift: []DriftRule[*nestedPtrOutput]{
				ReplaceOnDrift(cidrOutput, func(recorded, observed string) bool {
					return recorded != observed
				}),
			},
		},
	})
	require.NoError(t, err)

	reasons, err := def.knownReplacementReasons(
		nestedPtrResource{Net: nil},
		nestedPtrResource{Net: &nestedPtrNet{CIDR: "10.0.0.0/16"}},
		nil, nil,
		&nestedPtrOutput{Net: nil},
		&nestedPtrOutput{Net: &nestedPtrNet{CIDR: "10.1.0.0/16"}},
		nil, false,
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"net.cidr"}, reasons)
}

func TestInputValuesEqualComparesUnexportedOnlyStructs(t *testing.T) {
	def, err := resolveResourceDefinition(ResourceDefinition[
		nestedPtrResource, *nestedPtrOutput, any,
	]{SchemaVersion: 1})
	require.NoError(t, err)

	t1 := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	eq, err := def.inputsEqual(
		nestedPtrResource{When: t1, Addr: netip.MustParseAddr("10.0.0.1")},
		nestedPtrResource{When: t2, Addr: netip.MustParseAddr("10.0.0.1")},
	)
	require.NoError(t, err)
	assert.False(t, eq, "different time.Time values must not compare equal")

	eqAddr, err := def.inputsEqual(
		nestedPtrResource{When: t1, Addr: netip.MustParseAddr("10.0.0.1")},
		nestedPtrResource{When: t1, Addr: netip.MustParseAddr("10.0.0.2")},
	)
	require.NoError(t, err)
	assert.False(t, eqAddr, "different netip.Addr values must not compare equal")

	eqSame, err := def.inputsEqual(
		nestedPtrResource{When: t1, Addr: netip.MustParseAddr("10.0.0.1")},
		nestedPtrResource{When: t1, Addr: netip.MustParseAddr("10.0.0.1")},
	)
	require.NoError(t, err)
	assert.True(t, eqSame)
}

type panickingReceiverReg struct{}

func (panickingReceiverReg) NewReceiver() any {
	panic("boom in construct")
}

func TestNewReceiverGuardedRecoversPanics(t *testing.T) {
	got, err := newReceiverGuarded(panickingReceiverReg{})
	assert.Nil(t, got)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom in construct")
}

func TestApplyCompositeInputDefaultsClonesMembers(t *testing.T) {
	node := &Node{
		CompositeSyntaxBody: &syntax.FactoryBody{
			Inputs: []syntax.InputDecl{{
				Name: syntax.Ident{Name: "region"},
				Body: &lang.ObjectLit{
					Fields: []*lang.Field{{
						Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "default"},
						Value: &lang.StringLit{Value: "us-east-1"},
					}},
				},
			}},
		},
	}
	origMembers := map[string]*evaluatedValue{
		"name": {kind: valueScalar, scalar: "app", lifetimes: lifetimePublic},
	}
	inputs := &evaluatedValue{
		kind:    valueObject,
		members: origMembers,
	}
	require.NoError(t, applyCompositeInputDefaults(node, inputs))
	assert.Contains(t, inputs.members, "region")
	assert.NotContains(t, origMembers, "region",
		"applyCompositeInputDefaults must not mutate the original members map in place")
}
