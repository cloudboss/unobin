package runtime

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func TestEvalEqCoversNumericBytesAssetsAndContainers(t *testing.T) {
	assert.True(t, evalEq(nil, nil))
	assert.False(t, evalEq(nil, "x"))
	assert.True(t, evalEq(int64(42), float64(42)))
	assert.False(t, evalEq(int64(42), float64(42.5)))
	assert.True(t, evalEq([]byte("AB"), []any{int64('A'), int64('B')}))
	assert.True(t, evalEq([]any{int64('A'), int64('B')}, []byte("AB")))
	assert.False(t, evalEq([]byte("AB"), []any{int64(300), int64('B')}))
	assert.True(t, evalEq(asset.ContentRef("sha256:abc"), "sha256:abc"))
	assert.True(t, evalEq("sha256:abc", asset.PathRef("sha256:abc")))
	assert.True(t, evalEq(asset.ContentRef("sha256:abc"), asset.PathRef("sha256:abc")))
	assert.False(t, evalEq(asset.ContentRef("sha256:abc"), int64(1)))
	assert.True(t, evalEq(
		map[string]any{"a": []any{int64(1), "x"}},
		map[string]any{"a": []any{float64(1), "x"}},
	))
	assert.False(t, evalEq(
		map[string]any{"a": int64(1)},
		map[string]any{"a": int64(1), "b": int64(2)},
	))
}

func TestComputeTriggerVariants(t *testing.T) {
	baseNode := &Node{
		Address: "action.deploy",
		Kind:    NodeAction,
		Alias:   "ops",
		Type:    "run",
		Body:    &lang.ObjectLit{},
	}

	d1, err := ComputeTrigger(baseNode, map[string]any{"tag": "v1"}, &EvalContext{})
	require.NoError(t, err)
	assert.False(t, d1.AlwaysRerun)
	assert.False(t, d1.HasExplicit)
	assert.NotEmpty(t, d1.Hash)

	d2, err := ComputeTrigger(baseNode, map[string]any{"tag": "v2"}, &EvalContext{})
	require.NoError(t, err)
	assert.NotEqual(t, d1.Hash, d2.Hash)

	alwaysNode := &Node{
		Address: "action.always",
		Kind:    NodeAction,
		Alias:   "ops",
		Type:    "run",
		Body: &lang.ObjectLit{Fields: []*lang.Field{{
			Key:   lang.FieldKey{Name: "@trigger", Kind: lang.FieldIdent},
			Value: &lang.StringLit{Value: TriggerAlways},
		}}},
	}
	da, err := ComputeTrigger(alwaysNode, nil, &EvalContext{})
	require.NoError(t, err)
	assert.True(t, da.AlwaysRerun)
	assert.True(t, da.HasExplicit)
	assert.Empty(t, da.Hash)

	pendingNode := &Node{
		Address: "action.pending",
		Kind:    NodeAction,
		Alias:   "ops",
		Type:    "run",
		Body: &lang.ObjectLit{Fields: []*lang.Field{{
			Key: lang.FieldKey{Name: "@trigger", Kind: lang.FieldIdent},
			Value: &lang.DotPath{
				Root:     &lang.Ident{Name: "resource"},
				Segments: []lang.DotSegment{{Name: "missing"}},
			},
		}}},
	}
	dp, err := ComputeTrigger(pendingNode, nil, &EvalContext{})
	require.NoError(t, err)
	assert.True(t, dp.HasExplicit)
	assert.False(t, dp.AlwaysRerun)
	assert.Empty(t, dp.Hash)

	badNode := &Node{Address: "action.bad", Kind: NodeAction, Body: &lang.StringLit{Value: "x"}}
	_, err = ComputeTrigger(badNode, nil, &EvalContext{})
	require.Error(t, err)
}

func TestNonpersistentPolicyHelpers(t *testing.T) {
	dag := &DAG{
		Nodes: map[string]*Node{
			"data-source.ephemeral": {
				Address:       "data-source.ephemeral",
				Kind:          NodeDataSource,
				Nonpersistent: true,
			},
			"data-source.ephemeral/data-source.child": {
				Address:   "data-source.ephemeral/data-source.child",
				Kind:      NodeDataSource,
				Composite: "data-source.ephemeral",
			},
			"data-source.regular": {
				Address: "data-source.regular",
				Kind:    NodeDataSource,
			},
		},
	}

	set := nonpersistentLookupSet(dag)
	assert.True(t, set["data-source.ephemeral"])
	assert.True(t, set["data-source.ephemeral/data-source.child"])
	assert.False(t, set["data-source.regular"])

	tempVal := &evaluatedValue{
		kind:      valueScalar,
		scalar:    "tok",
		lifetimes: lifetimeTemporary,
		origins:   []lookupOrigin{{address: "data-source.ephemeral"}},
	}
	nested := &evaluatedValue{
		kind: valueObject,
		members: map[string]*evaluatedValue{
			"auth": {
				kind:     valueList,
				elements: []*evaluatedValue{tempVal},
			},
		},
	}
	err := rejectTemporaryValue("output.token", nested)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth[0]")
}

type parallelItemCounters struct {
	creates atomic.Int32
	reads   atomic.Int32
	deletes atomic.Int32
}

type parallelItemInput struct {
	Name string
}

type parallelItemOutput struct {
	ID string
}

var activeParallelCounters atomic.Pointer[parallelItemCounters]

func (r *parallelItemInput) Create(context.Context, any) (*parallelItemOutput, error) {
	if c := activeParallelCounters.Load(); c != nil {
		c.creates.Add(1)
	}
	return &parallelItemOutput{ID: "id-" + r.Name}, nil
}

func (r *parallelItemInput) Read(
	_ context.Context, _ any, _ Prior[parallelItemInput, *parallelItemOutput, any],
) (*parallelItemOutput, error) {
	if c := activeParallelCounters.Load(); c != nil {
		c.reads.Add(1)
	}
	return &parallelItemOutput{ID: "id-" + r.Name}, nil
}

func (r *parallelItemInput) Update(
	_ context.Context, _ any, _ Prior[parallelItemInput, *parallelItemOutput, any],
) (*parallelItemOutput, error) {
	return &parallelItemOutput{ID: "id-" + r.Name}, nil
}

func (r *parallelItemInput) Delete(
	context.Context, any, Prior[parallelItemInput, *parallelItemOutput, any],
) error {
	if c := activeParallelCounters.Load(); c != nil {
		c.deletes.Add(1)
	}
	return nil
}

func TestParallelLifecycleRace(t *testing.T) {
	counters := &parallelItemCounters{}
	activeParallelCounters.Store(counters)
	t.Cleanup(func() { activeParallelCounters.Store(nil) })

	reg := MakeResource[parallelItemInput, *parallelItemOutput, any](
		testResourceDefinition[parallelItemInput, *parallelItemOutput, any](),
	)

	nodes := map[string]*Node{}
	edges := map[string][]string{}
	for i := range 8 {
		name := fmt.Sprintf("r%d", i)
		addr := "resource." + name
		nodes[addr] = &Node{
			Address: addr,
			Kind:    NodeResource,
			Alias:   "lib",
			Type:    "item",
			Body: &lang.ObjectLit{Fields: []*lang.Field{{
				Key:   lang.FieldKey{Name: "name", Kind: lang.FieldIdent},
				Value: &lang.StringLit{Value: name},
			}}},
		}
		edges[addr] = nil
	}

	dag := &DAG{Nodes: nodes, Edges: edges}
	libs := map[string]*Library{
		"lib": {
			Name:      "lib",
			Resources: map[string]ResourceRegistration{"item": reg},
		},
	}
	store, err := local.NewStore(t.TempDir(), "parallel-test", "dev", encrypters.Noop{})
	require.NoError(t, err)

	newExec := func(destroy bool) *Executor {
		return &Executor{
			DAG:         dag,
			Libraries:   libs,
			Store:       store,
			Factory:     state.FactoryInfo{Name: "parallel-test"},
			Parallelism: 4,
			Destroy:     destroy,
		}
	}

	res, err := planAndApply(newExec(false))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, int32(8), counters.creates.Load())

	_, err = newExec(false).Refresh(t.Context())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, counters.reads.Load(), int32(8))

	_, err = planAndApply(newExec(true))
	require.NoError(t, err)
	assert.Equal(t, int32(8), counters.deletes.Load())

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.NotNil(t, snap)
	assert.Equal(t, state.CurrentFormatVersion, snap.FormatVersion)
	assert.Empty(t, snap.Entries)
}
