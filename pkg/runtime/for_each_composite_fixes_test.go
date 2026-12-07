package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestPairKeyDepsInCompositeAndMixedRefs(t *testing.T) {
	nodes := map[string]*Node{
		"resource.a":      {Address: "resource.a", Kind: NodeResource},
		"comp/resource.a": {Address: "comp/resource.a", Kind: NodeResource, Composite: "comp"},
		"comp/resource.b": {Address: "comp/resource.b", Kind: NodeResource, Composite: "comp"},
	}

	eachKeyRef := &lang.DotPath{
		Root: &lang.Ident{Name: "resource"},
		Segments: []lang.DotSegment{
			{Name: "a"},
			{Index: &lang.DotPath{
				Root:     &lang.Ident{Name: "@each"},
				Segments: []lang.DotSegment{{Name: "key"}},
			}},
			{Name: "id"},
		},
	}
	inCompBody := &lang.ObjectLit{
		Fields: []*lang.Field{{
			Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "ref"},
			Value: eachKeyRef,
		}},
	}
	gotComp := pairKeyDeps(inCompBody, nodes, "comp")
	assert.Equal(t, map[string]bool{"comp/resource.a": true}, gotComp)

	mixedBody := &lang.ObjectLit{
		Fields: []*lang.Field{
			{
				Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "paired"},
				Value: eachKeyRef,
			},
			{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "shared"},
				Value: &lang.DotPath{
					Root: &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{
						{Name: "a"},
						{Index: &lang.StringLit{Value: "shared"}},
						{Name: "id"},
					},
				},
			},
		},
	}
	gotMixed := pairKeyDeps(mixedBody, nodes, "")
	assert.Nil(t, gotMixed)
}

func TestEmptyNestedCompositeInheritsEnclosingBoundaryDeps(t *testing.T) {
	netNode := &Node{Address: "resource.net", Kind: NodeResource}
	outerNode := &Node{
		Address:             "resource.outer",
		Kind:                NodeResource,
		CompositeSyntaxBody: &syntax.FactoryBody{},
		Body: &lang.ObjectLit{
			Fields: []*lang.Field{{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "net"},
				Value: &lang.DotPath{
					Root:     &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{{Name: "net"}, {Name: "id"}},
				},
			}},
		},
	}
	innerNode := &Node{
		Address:             "resource.outer/resource.inner",
		Kind:                NodeResource,
		Composite:           "resource.outer",
		CompositeSyntaxBody: &syntax.FactoryBody{},
		Body:                &lang.ObjectLit{},
	}
	nodes := map[string]*Node{
		netNode.Address:   netNode,
		outerNode.Address: outerNode,
		innerNode.Address: innerNode,
	}
	sl := newScopeLocals(nil, nodes)
	boundaryRefs := map[string][]string{}
	deps := computeDeps(innerNode, nodes, sl, boundaryRefs, nil)
	assert.Contains(t, deps, "resource.net")
}

func TestFinalizeResourceReadFallbackNotFoundClearsPendingFields(t *testing.T) {
	e := &Executor{}
	step := &PlanStep{
		Address:                   "resource.x",
		Kind:                      NodeResource,
		Decision:                  DecisionReplace,
		ReplacementReasons:        []string{"name"},
		PendingReplacementReasons: []string{"region"},
		AllowedDecisions:          []Decision{DecisionUpdate, DecisionReplace},
	}
	pr := &pendingRead{
		step:            step,
		err:             ErrNotFound,
		fallbackBinding: &state.Binding{Alias: "old"},
		fallbackErr:     ErrNotFound,
	}
	require.NoError(t, e.finalizeResourceRead(pr))
	assert.Equal(t, DecisionCreate, step.Decision)
	assert.Nil(t, step.ReplacementReasons)
	assert.Nil(t, step.PendingReplacementReasons)
	assert.Nil(t, step.AllowedDecisions)
}

func TestNewCompositePlanStepSetsBinding(t *testing.T) {
	e := &Executor{DAG: &DAG{Nodes: map[string]*Node{}}}
	node := &Node{
		Address:             "resource.app",
		Kind:                NodeResource,
		Alias:               "mods",
		Type:                "service",
		LibraryPath:         "example.com/mods",
		CompositeSyntaxBody: &syntax.FactoryBody{},
	}
	step, err := e.newCompositePlanStep(nil, node, "resource.app['web']", &EvalContext{}, nil)
	require.NoError(t, err)
	require.NotNil(t, step.Binding)
	assert.Equal(t, "mods", step.Binding.Alias)
	assert.Equal(t, "example.com/mods", step.Binding.LibraryPath)
	assert.Equal(t, "service", step.Binding.Export)
}
