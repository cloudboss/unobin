package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestComputeTriggerPropagatesEvalErrors(t *testing.T) {
	node := &Node{
		Address: "action.a",
		Kind:    NodeAction,
		Body: &lang.ObjectLit{
			Fields: []*lang.Field{{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@trigger"},
				Value: &lang.Infix{
					Op:    "/",
					Left:  &lang.NumberLit{Value: "1", ParsedInt: 1},
					Right: &lang.NumberLit{Value: "0", ParsedInt: 0},
				},
			}},
		},
	}
	_, err := ComputeTrigger(node, nil, &EvalContext{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "division by zero")
}

func TestSensitivityForEachBracketAndCacheIsolation(t *testing.T) {
	libs := map[string]*Library{
		"demo": {
			Name: "demo",
			Schema: &LibrarySchema{
				Resources: map[string]*TypeSchema{
					"db": {SensitiveOutputs: []string{"password"}},
				},
			},
		},
	}
	dbNode := &Node{
		Address: "resource.db",
		Kind:    NodeResource,
		Alias:   "demo",
		Type:    "db",
	}
	dbsNode := &Node{
		Address: "resource.dbs",
		Kind:    NodeResource,
		Alias:   "demo",
		Type:    "db",
		ForEach: &lang.ObjectLit{},
	}
	compBody := &syntax.FactoryBody{
		Outputs: []syntax.OutputDecl{{
			Name: syntax.Ident{Name: "pw"},
			Body: &lang.ObjectLit{
				Fields: []*lang.Field{{
					Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "value"},
					Value: &lang.DotPath{
						Root:     &lang.Ident{Name: "resource"},
						Segments: []lang.DotSegment{{Name: "inner"}, {Name: "password"}},
					},
				}},
			},
		}},
	}
	compBoundary := &Node{
		Address:             "resource.comp",
		Kind:                NodeResource,
		CompositeSyntaxBody: compBody,
		Libraries:           libs,
	}
	innerDB := &Node{
		Address:   "resource.comp/resource.inner",
		Kind:      NodeResource,
		Composite: "resource.comp",
		Alias:     "demo",
		Type:      "db",
	}
	dag := &DAG{
		Nodes: map[string]*Node{
			dbNode.Address:       dbNode,
			dbsNode.Address:      dbsNode,
			compBoundary.Address: compBoundary,
			innerDB.Address:      innerDB,
		},
	}
	sa := newSensitivityAnalyzerFromSource(
		nil,
		&syntax.FactoryBody{
			Inputs: []syntax.InputDecl{{
				Name: syntax.Ident{Name: "secrets"},
				Body: &lang.ObjectLit{
					Fields: []*lang.Field{{
						Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "@sensitive"},
						Value: &lang.BoolLit{Value: true},
					}},
				},
			}},
		},
		libs,
		dag,
	)

	// 1. @for-each over sensitive input taints @each.value.
	forEachBody := &lang.ObjectLit{
		Fields: []*lang.Field{
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@for-each"},
				Value: &lang.DotPath{
					Root:     &lang.Ident{Name: "input"},
					Segments: []lang.DotSegment{{Name: "secrets"}},
				},
			},
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "token"},
				Value: &lang.DotPath{
					Root:     &lang.Ident{Name: "@each"},
					Segments: []lang.DotSegment{{Name: "value"}},
				},
			},
		},
	}
	assert.Equal(t, []string{"token"}, sa.sensitiveInputs(forEachBody, ""))

	// 2. Bracket string indexing on resource and for-each resource.
	bracketBody := &lang.ObjectLit{
		Fields: []*lang.Field{
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "direct"},
				Value: &lang.DotPath{
					Root: &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{
						{Name: "db"},
						{Index: &lang.StringLit{Value: "password"}},
					},
				},
			},
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "indexed"},
				Value: &lang.DotPath{
					Root: &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{
						{Name: "dbs"},
						{Index: &lang.StringLit{Value: "primary"}},
						{Index: &lang.StringLit{Value: "password"}},
					},
				},
			},
		},
	}
	assert.Equal(t, []string{"direct", "indexed"}, sa.sensitiveInputs(bracketBody, ""))

	// 3. compositeTypeOutputs (nodes == nil) must not poison compositeSensitivity (nodes != nil).
	_ = sa.compositeTypeOutputs(&CompositeType{SyntaxBody: compBody, Libraries: libs})
	assert.Equal(t, []string{"pw"}, sa.sensitiveOutputs(compBoundary))
}

func TestScrubProjectionFromLiveHandlesMismatchedListLengths(t *testing.T) {
	saved := state.Projection{
		Kind: state.ProjectionList,
		Items: []state.Projection{
			{
				Kind: state.ProjectionObject,
				Members: map[string]state.Projection{
					"name":  {Kind: state.ProjectionKnown, Value: "a"},
					"token": {Kind: state.ProjectionKnown, Value: "secret-1"},
				},
			},
			{
				Kind: state.ProjectionObject,
				Members: map[string]state.Projection{
					"name":  {Kind: state.ProjectionKnown, Value: "b"},
					"token": {Kind: state.ProjectionKnown, Value: "secret-2"},
				},
			},
		},
	}
	live := state.Projection{
		Kind: state.ProjectionList,
		Items: []state.Projection{
			{
				Kind: state.ProjectionObject,
				Members: map[string]state.Projection{
					"name":  {Kind: state.ProjectionKnown, Value: "x"},
					"token": {Kind: state.ProjectionTemporary},
				},
			},
		},
	}
	got := scrubProjectionFromLive(saved, live)
	require.Len(t, got.Items, 2)
	assert.Equal(t, state.ProjectionTemporary, got.Items[0].Members["token"].Kind)
	assert.Equal(t, state.ProjectionTemporary, got.Items[1].Members["token"].Kind)
	assert.Equal(t, "a", got.Items[0].Members["name"].Value)
	assert.Equal(t, "b", got.Items[1].Members["name"].Value)
}

func TestTemporaryLifetimesPreservedOnKnownValuesAndComprehensionShortCircuit(t *testing.T) {
	origin := lookupOrigin{address: "data-source.ephemeral"}
	known := &evaluatedValue{kind: valueScalar, scalar: "ok", lifetimes: lifetimePublic}
	attached := attachParentMetadata(known, []lookupOrigin{origin}, nil, nil)
	assert.Equal(t, lifetimeTemporary, attached.lifetimes)

	ctrl := &evaluatedValue{
		kind:      valueScalar,
		scalar:    true,
		origins:   []lookupOrigin{origin},
		lifetimes: lifetimeTemporary,
	}
	controlled := controlledValue(known, ctrl)
	assert.Equal(t, lifetimeTemporary, controlled.lifetimes)

	// Comprehension: first item evaluates temporary value, second item has pending filter.
	tempElem := &evaluatedValue{
		kind:      valueScalar,
		scalar:    "tok",
		origins:   []lookupOrigin{origin},
		lifetimes: lifetimeTemporary,
	}
	pendingFlag := pendingEvaluatedValue(
		[]valuePrerequisite{{address: "resource.late.ready"}}, nil, lifetimePublic,
	)
	list := listEvaluatedValue([]*evaluatedValue{
		objectEvaluatedValue(map[string]*evaluatedValue{
			"ok":  {kind: valueScalar, scalar: true, lifetimes: lifetimePublic},
			"val": tempElem,
		}),
		objectEvaluatedValue(map[string]*evaluatedValue{
			"ok":  pendingFlag,
			"val": {kind: valueScalar, scalar: "pub", lifetimes: lifetimePublic},
		}),
	})
	scope := &EvalContext{
		boundValues: map[string]*evaluatedValue{"xs": list},
	}
	comp := &lang.Comprehension{
		Kind:   lang.CompList,
		Names:  []string{"x"},
		Source: &lang.Ident{Name: "xs"},
		Filter: &lang.DotPath{
			Root:     &lang.Ident{Name: "x"},
			Segments: []lang.DotSegment{{Name: "ok"}},
		},
		Value: &lang.DotPath{
			Root:     &lang.Ident{Name: "x"},
			Segments: []lang.DotSegment{{Name: "val"}},
		},
	}
	got, err := evaluateComprehension(comp, scope)
	require.NoError(t, err)
	assert.True(t, got.isPending())
	assert.True(t, got.hasTemporaryOrigin())
	assert.NotZero(t, got.lifetimes&lifetimeTemporary)
}
