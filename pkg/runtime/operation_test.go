package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOperationContextCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	first := newOperationContext(parent)
	second := newOperationContext(context.Background())
	t.Cleanup(second.finish)
	cancel()
	require.ErrorIs(t, first.ctx.Err(), context.Canceled)
	require.NoError(t, second.ctx.Err())
	first.finish()
	first.finish()
	select {
	case <-first.done:
	default:
		t.Fatal("operation did not finish")
	}
}

func TestRunStateConfigurationsRemainWithTheirOperation(t *testing.T) {
	exec := &Executor{DAG: &DAG{Nodes: map[string]*Node{}}, Store: newStateStore(t)}
	first, err := exec.initRun(context.Background())
	require.NoError(t, err)
	t.Cleanup(first.operation.finish)
	first.operation.storeInternalConfiguration("library-config.example", "first")
	cfgVal, err := newEvaluatedValue(map[string]any{"endpoint": "first"})
	require.NoError(t, err)
	first.operation.storeInternalConfigurationInput("library-config.example", cfgVal)
	first.operation.storePriorInternalConfiguration("library-config.example", "prior")

	second, err := exec.initRun(context.Background())
	require.NoError(t, err)
	t.Cleanup(second.operation.finish)
	_, ok := second.operation.internalConfiguration("library-config.example")
	require.False(t, ok)
	_, ok = second.operation.priorInternalConfiguration("library-config.example")
	require.False(t, ok)
	second.operation.storeInternalConfiguration("library-config.example", "second")

	value, ok := first.operation.internalConfiguration("library-config.example")
	require.True(t, ok)
	require.Equal(t, "first", value)
	prior, ok := first.operation.priorInternalConfiguration("library-config.example")
	require.True(t, ok)
	require.Equal(t, "prior", prior)

	inputVal, ok := first.operation.internalConfigurationInput("library-config.example")
	require.True(t, ok)
	input, err := inputVal.ordinaryMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"endpoint": "first"}, input)
	input["endpoint"] = "mutated"
	inputVal, _ = first.operation.internalConfigurationInput("library-config.example")
	input, err = inputVal.ordinaryMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"endpoint": "first"}, input)
}

func TestPriorScopePreparationSharesOperation(t *testing.T) {
	exec := &Executor{DAG: &DAG{Nodes: map[string]*Node{}}, Store: newStateStore(t)}
	rs, err := exec.initRun(context.Background())
	require.NoError(t, err)
	t.Cleanup(rs.operation.finish)
	prior, err := exec.newStateScopes(rs.operation, rs.next, nil)
	require.NoError(t, err)
	require.Same(t, rs.operation, prior.operation)
	rs.operation.storeInternalConfiguration("library-config.example", "current")
	prior.operation.storePriorInternalConfiguration("library-config.example", "prior")
	value, ok := prior.operation.internalConfiguration("library-config.example")
	require.True(t, ok)
	require.Equal(t, "current", value)
	value, ok = rs.operation.priorInternalConfiguration("library-config.example")
	require.True(t, ok)
	require.Equal(t, "prior", value)
}
