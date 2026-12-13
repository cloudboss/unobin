package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type actionPlanBox struct {
	Name string
}

type actionPlanBoxOut struct {
	ID string
}

func (b *actionPlanBox) Create(context.Context, any) (*actionPlanBoxOut, error) {
	return &actionPlanBoxOut{ID: b.Name}, nil
}

func (b *actionPlanBox) Read(
	_ context.Context, _ any, p Prior[actionPlanBox, *actionPlanBoxOut, any],
) (*actionPlanBoxOut, error) {
	return p.Outputs, nil
}

func (b *actionPlanBox) Update(
	_ context.Context, _ any, _ Prior[actionPlanBox, *actionPlanBoxOut, any],
) (*actionPlanBoxOut, error) {
	return &actionPlanBoxOut{ID: b.Name}, nil
}

func (b *actionPlanBox) Delete(
	context.Context, any, Prior[actionPlanBox, *actionPlanBoxOut, any],
) error {
	return nil
}

type actionPlanRun struct {
	Input string
}

type actionPlanRunOut struct {
	Token string
}

func (a *actionPlanRun) Run(context.Context, any) (*actionPlanRunOut, error) {
	return &actionPlanRunOut{Token: "tok-" + a.Input}, nil
}

func TestUpgradeActionRerunHandlesForEachAndCompositeTargets(t *testing.T) {
	serverNode := &Node{
		Address: "resource.server",
		Kind:    NodeResource,
		ForEach: &lang.ObjectLit{},
	}
	netComp := &Node{
		Address:             "resource.net",
		Kind:                NodeResource,
		CompositeSyntaxBody: &syntax.FactoryBody{},
	}
	vpcNode := &Node{
		Address:   "resource.net/resource.vpc",
		Kind:      NodeResource,
		Composite: "resource.net",
	}
	reloadAction := &Node{
		Address: "action.reload",
		Kind:    NodeAction,
		Body: &lang.ObjectLit{
			Fields: []*lang.Field{{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "host"},
				Value: &lang.DotPath{
					Root: &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{
						{Name: "server"},
						{Index: &lang.StringLit{Value: "web"}},
						{Name: "id"},
					},
				},
			}},
		},
	}
	notifyAction := &Node{
		Address: "action.notify",
		Kind:    NodeAction,
		Body: &lang.ObjectLit{
			Fields: []*lang.Field{{
				Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "vpc"},
				Value: &lang.DotPath{
					Root:     &lang.Ident{Name: "resource"},
					Segments: []lang.DotSegment{{Name: "net"}, {Name: "id"}},
				},
			}},
		},
	}
	dag := &DAG{
		Nodes: map[string]*Node{
			serverNode.Address:   serverNode,
			netComp.Address:      netComp,
			vpcNode.Address:      vpcNode,
			reloadAction.Address: reloadAction,
			notifyAction.Address: notifyAction,
		},
	}
	sl := newScopeLocals(nil, dag.Nodes)
	steps := []*PlanStep{
		{Address: "resource.server['web']", Kind: NodeResource, Decision: DecisionUpdate},
		{Address: "resource.net/resource.vpc", Kind: NodeResource, Decision: DecisionUpdate},
		{Address: "resource.net", Kind: NodeResource, Composite: true, Decision: DecisionEval},
		{Address: "action.reload", Kind: NodeAction, Decision: DecisionSkip, TriggerHash: "h1"},
		{Address: "action.notify", Kind: NodeAction, Decision: DecisionSkip, TriggerHash: "h2"},
	}

	rs := &runState{scopeLocals: sl}
	for _, step := range steps {
		rs.indexStepChanges(step)
	}
	(&Executor{DAG: dag}).upgradeActionRerun(rs, steps)
	assert.Equal(t, DecisionRerun, steps[3].Decision)
	assert.Empty(t, steps[3].TriggerHash)
	assert.Equal(t, DecisionRerun, steps[4].Decision)
	assert.Empty(t, steps[4].TriggerHash)
}

func TestPlanActionRerunMarksDownstreamPending(t *testing.T) {
	store := newStateStore(t)
	libs := map[string]*Library{
		"demo": {
			Name: "demo",
			Resources: map[string]ResourceRegistration{
				"box": MakeResource[actionPlanBox, *actionPlanBoxOut, any](
					ResourceDefinition[actionPlanBox, *actionPlanBoxOut, any]{SchemaVersion: 1},
				),
			},
			Actions: map[string]ActionRegistration{
				"run": MakeAction[actionPlanRun, *actionPlanRunOut, any](),
			},
		},
	}

	makeBody := func(boxName string) syntax.FactoryBody {
		return syntax.FactoryBody{
			Resources: []syntax.NodeDecl{
				{
					Kind:     syntax.NodeResource,
					Name:     syntax.Ident{Name: "src"},
					Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "demo"}, Export: syntax.Ident{Name: "box"}},
					Body: &lang.ObjectLit{
						Fields: []*lang.Field{{
							Key:   lang.FieldKey{Kind: lang.FieldIdent, Name: "name"},
							Value: &lang.StringLit{Value: boxName},
						}},
					},
				},
				{
					Kind:     syntax.NodeResource,
					Name:     syntax.Ident{Name: "sink"},
					Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "demo"}, Export: syntax.Ident{Name: "box"}},
					Body: &lang.ObjectLit{
						Fields: []*lang.Field{{
							Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "name"},
							Value: &lang.DotPath{
								Root:     &lang.Ident{Name: "action"},
								Segments: []lang.DotSegment{{Name: "act"}, {Name: "token"}},
							},
						}},
					},
				},
			},
			Actions: []syntax.NodeDecl{{
				Kind:     syntax.NodeAction,
				Name:     syntax.Ident{Name: "act"},
				Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "demo"}, Export: syntax.Ident{Name: "run"}},
				Body: &lang.ObjectLit{
					Fields: []*lang.Field{
						{
							Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "@trigger"},
							Value: &lang.ArrayLit{
								Elements: []lang.Expr{&lang.StringLit{Value: "fixed"}},
							},
						},
						{
							Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "input"},
							Value: &lang.DotPath{
								Root:     &lang.Ident{Name: "resource"},
								Segments: []lang.DotSegment{{Name: "src"}, {Name: "id"}},
							},
						},
					},
				},
			}},
		}
	}

	stack := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}
	body1 := makeBody("v1")
	exec1 := &Executor{
		DAG:          BuildSyntaxDAG(body1, libs),
		SyntaxSource: &body1,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	}
	applyOnce(t, exec1)

	body2 := makeBody("v2")
	exec2 := &Executor{
		DAG:          BuildSyntaxDAG(body2, libs),
		SyntaxSource: &body2,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	}
	plan, err := exec2.Plan(context.Background())
	require.NoError(t, err)

	actStep := stepFor(plan, "action.act")
	require.NotNil(t, actStep)
	assert.Equal(t, DecisionRerun, actStep.Decision)

	sinkStep := stepFor(plan, "resource.sink")
	require.NotNil(t, sinkStep)
	assert.NotEmpty(t, sinkStep.UnresolvedInputs["name"],
		"downstream resource must see action.act.token as pending when action.act reruns")
}

func TestReconcileCompositeOutputsPropagatesToSiblingInDAGOrder(t *testing.T) {
	// resource.b (shorter name) depends on resource.longer_a, which reads resource.root.
	compABody := syntax.FactoryBody{
		Inputs: []syntax.InputDecl{{Name: syntax.Ident{Name: "val"}}},
		Outputs: []syntax.OutputDecl{{
			Name: syntax.Ident{Name: "out"},
			Body: &lang.ObjectLit{
				Fields: []*lang.Field{{
					Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "value"},
					Value: &lang.DotPath{
						Root:     &lang.Ident{Name: "input"},
						Segments: []lang.DotSegment{{Name: "val"}},
					},
				}},
			},
		}},
	}
	compBBody := syntax.FactoryBody{
		Inputs: []syntax.InputDecl{{Name: syntax.Ident{Name: "from-a"}}},
		Outputs: []syntax.OutputDecl{{
			Name: syntax.Ident{Name: "final"},
			Body: &lang.ObjectLit{
				Fields: []*lang.Field{{
					Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "value"},
					Value: &lang.DotPath{
						Root:     &lang.Ident{Name: "input"},
						Segments: []lang.DotSegment{{Name: "from-a"}},
					},
				}},
			},
		}},
	}
	libs := map[string]*Library{
		"mods": {
			Name: "mods",
			ResourceComposites: map[string]*CompositeType{
				"ca": {Name: "ca", SyntaxBody: &compABody},
				"cb": {Name: "cb", SyntaxBody: &compBBody},
			},
		},
		"demo": {Name: "demo"},
	}
	rootBody := syntax.FactoryBody{
		Resources: []syntax.NodeDecl{
			{
				Kind:     syntax.NodeResource,
				Name:     syntax.Ident{Name: "root"},
				Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "demo"}, Export: syntax.Ident{Name: "item"}},
				Body:     &lang.ObjectLit{},
			},
			{
				Kind:     syntax.NodeResource,
				Name:     syntax.Ident{Name: "longer_a"},
				Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "mods"}, Export: syntax.Ident{Name: "ca"}},
				Body: &lang.ObjectLit{
					Fields: []*lang.Field{{
						Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "val"},
						Value: &lang.DotPath{
							Root:     &lang.Ident{Name: "resource"},
							Segments: []lang.DotSegment{{Name: "root"}, {Name: "v"}},
						},
					}},
				},
			},
			{
				Kind:     syntax.NodeResource,
				Name:     syntax.Ident{Name: "b"},
				Selector: syntax.NodeSelector{Alias: syntax.Ident{Name: "mods"}, Export: syntax.Ident{Name: "cb"}},
				Body: &lang.ObjectLit{
					Fields: []*lang.Field{{
						Key: lang.FieldKey{Kind: lang.FieldIdent, Name: "from-a"},
						Value: &lang.DotPath{
							Root:     &lang.Ident{Name: "resource"},
							Segments: []lang.DotSegment{{Name: "longer_a"}, {Name: "out"}},
						},
					}},
				},
			},
		},
	}
	dag := BuildSyntaxDAG(rootBody, libs)
	order, err := dag.TopologicalOrder()
	require.NoError(t, err)
	e := &Executor{DAG: dag, SyntaxSource: &rootBody, Libraries: libs}
	eval, err := e.newEvalScope(nil, nil)
	require.NoError(t, err)
	rs := &runState{
		order:      order,
		eval:       eval,
		composites: map[string]*EvalContext{},
		next:       &state.Snapshot{},
	}
	require.NoError(t, seedScopeValue(rs.eval, NodeResource, "resource.root", "", map[string]any{"v": "old"}))
	_, err = e.ensureCompositeScope(rs, "resource.longer_a")
	require.NoError(t, err)
	require.NoError(t, e.finalizeComposite(rs, dag.Nodes["resource.longer_a"], "resource.longer_a", nil, nil))
	_, err = e.ensureCompositeScope(rs, "resource.b")
	require.NoError(t, err)
	require.NoError(t, e.finalizeComposite(rs, dag.Nodes["resource.b"], "resource.b", nil, nil))

	require.NoError(t, seedScopeValue(rs.eval, NodeResource, "resource.root", "", map[string]any{"v": "new"}))
	pf := &PlanFile{
		Steps: []PlanStep{
			{Address: "resource.root", Kind: NodeResource, Decision: DecisionNoOp},
			{Address: "resource.longer_a", Kind: NodeResource, Composite: true, Decision: DecisionEval},
			{Address: "resource.b", Kind: NodeResource, Composite: true, Decision: DecisionEval},
		},
	}
	changed := map[string]bool{"resource.root": true}
	require.NoError(t, e.reconcileCompositeOutputs(rs, pf, changed))

	entA := rs.nextEntry("resource.longer_a")
	require.NotNil(t, entA)
	assert.Equal(t, "new", entA.Outputs["out"])
	entB := rs.nextEntry("resource.b")
	require.NotNil(t, entB)
	assert.Equal(t, "new", entB.Outputs["final"])
}
