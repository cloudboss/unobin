package check

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/stateref"
)

func TestForEachNestingDetectsNestedForEachComposite(t *testing.T) {
	dag := &runtime.DAG{
		Nodes: map[string]*runtime.Node{
			"resource.outer": {
				Address:             "resource.outer",
				Kind:                runtime.NodeResource,
				CompositeSyntaxBody: &syntax.FactoryBody{},
				ForEach:             &lang.ArrayLit{},
				Body:                &lang.ObjectLit{},
			},
			"resource.outer/resource.inner": {
				Address:   "resource.outer/resource.inner",
				Kind:      runtime.NodeResource,
				Composite: "resource.outer",
				ForEach:   &lang.ArrayLit{},
				Body:      &lang.ObjectLit{},
			},
		},
	}

	checker := &Checker{dag: dag}
	errs := checker.ForEachNesting()
	require.Equal(t, 1, errs.Len())
	assert.Contains(t, errs.Err().Error(), "resource.outer/resource.inner")
	assert.Contains(t, errs.Err().Error(), "@for-each inside a @for-each composite")
}

func TestCollapseStateMoveCheckAndDestinationExists(t *testing.T) {
	a := stateref.EntryRef{Address: "resource.a"}
	b := stateref.EntryRef{Address: "resource.b"}
	c := stateref.EntryRef{Address: "resource.c"}

	edges := map[string]stateref.EntryRef{
		a.String(): b,
		b.String(): c,
	}
	final, ok := collapseStateMoveCheck(a, edges)
	require.True(t, ok)
	assert.Equal(t, c, final)

	cycle := map[string]stateref.EntryRef{
		a.String(): b,
		b.String(): a,
	}
	_, ok = collapseStateMoveCheck(a, cycle)
	assert.False(t, ok)

	dag := &runtime.DAG{
		Nodes: map[string]*runtime.Node{
			"resource.c": {Address: "resource.c", Kind: runtime.NodeResource},
		},
	}
	assert.True(t, stateMoveDestinationExists(dag, c))
	assert.False(t, stateMoveDestinationExists(dag, a))
	assert.False(t, stateMoveDestinationExists(nil, c))
}
