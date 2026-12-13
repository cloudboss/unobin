package runtime

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

func TestDAGNonpersistentLookupSetCachesAcrossScopes(t *testing.T) {
	dag := &DAG{
		Nodes: map[string]*Node{
			"data-source.ephemeral": {
				Address:       "data-source.ephemeral",
				Kind:          NodeDataSource,
				Nonpersistent: true,
			},
			"data-source.regular": {
				Address: "data-source.regular",
				Kind:    NodeDataSource,
			},
		},
	}
	for i := range 32 {
		addr := fmt.Sprintf("resource.comp%02d", i)
		dag.Nodes[addr] = &Node{
			Address:             addr,
			Kind:                NodeResource,
			CompositeSyntaxBody: &syntax.FactoryBody{},
		}
	}
	exec := &Executor{DAG: dag}

	var wg sync.WaitGroup
	scopes := make([]*EvalContext, 32)
	errs := make([]error, 32)
	for i := range 32 {
		wg.Go(func() {
			node := dag.Nodes[fmt.Sprintf("resource.comp%02d", i)]
			scopes[i], errs[i] = exec.newValueScope(node, nil)
		})
	}
	wg.Wait()

	for i := range 32 {
		require.NoError(t, errs[i])
		assert.Equal(
			t, map[string]bool{"data-source.ephemeral": true}, scopes[i].nonpersistentLookups,
		)
	}
}
