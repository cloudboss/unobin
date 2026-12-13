package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// subnetLike has a tag input and a stable id output; updating it
// never changes the id, like a cloud subnet whose tags are synced.
type subnetLike struct {
	Tag       string
	updateErr error
}

type subnetLikeOutput struct {
	Tag string
	ID  string
}

func (r *subnetLike) Create(_ context.Context, _ any) (*subnetLikeOutput, error) {
	return &subnetLikeOutput{Tag: r.Tag, ID: "subnet-1"}, nil
}

func (r *subnetLike) Read(
	_ context.Context, _ any, prior Prior[subnetLike, *subnetLikeOutput, any],
) (*subnetLikeOutput, error) {
	if prior.Outputs == nil {
		return nil, ErrNotFound
	}
	return prior.Outputs, nil
}

func (r *subnetLike) Update(
	_ context.Context, _ any, _ Prior[subnetLike, *subnetLikeOutput, any],
) (*subnetLikeOutput, error) {
	if r.updateErr != nil {
		return nil, r.updateErr
	}
	return &subnetLikeOutput{Tag: r.Tag, ID: "subnet-1"}, nil
}

func (r *subnetLike) Delete(
	_ context.Context, _ any, _ Prior[subnetLike, *subnetLikeOutput, any],
) error {
	return nil
}

// instanceLike replace-marks its ref field, like an instance pinned
// to a subnet id.
type instanceLike struct {
	Ref string
}

type instanceLikeOutput struct {
	Ref string
	ID  string
}

func (r *instanceLike) Create(_ context.Context, _ any) (*instanceLikeOutput, error) {
	return &instanceLikeOutput{Ref: r.Ref, ID: "inst-1"}, nil
}

func (r *instanceLike) Read(
	_ context.Context, _ any, prior Prior[instanceLike, *instanceLikeOutput, any],
) (*instanceLikeOutput, error) {
	if prior.Outputs == nil {
		return nil, ErrNotFound
	}
	return prior.Outputs, nil
}

func (r *instanceLike) Update(
	_ context.Context, _ any, _ Prior[instanceLike, *instanceLikeOutput, any],
) (*instanceLikeOutput, error) {
	return &instanceLikeOutput{Ref: r.Ref, ID: "inst-1"}, nil
}

func (r *instanceLike) Delete(
	_ context.Context, _ any, _ Prior[instanceLike, *instanceLikeOutput, any],
) error {
	return nil
}

func instanceLikeDefinition() ResourceDefinition[instanceLike, *instanceLikeOutput, any] {
	return ResourceDefinition[instanceLike, *instanceLikeOutput, any]{
		SchemaVersion: 1,
		Replace: Replacement[instanceLike, *instanceLikeOutput, any]{
			Fields: []AnyInputField[instanceLike]{
				InputField(func(input *instanceLike) *string { return &input.Ref }),
			},
		},
	}
}

// pinnedResource replace-marks its tag and mints a fresh id on every
// create, so replacing it hands downstream readers a new value. Its
// update never runs: any input change forces a replace.
type pinnedResource struct {
	Tag string

	gen *int64
}

func (r *pinnedResource) Create(_ context.Context, _ any) (*subnetLikeOutput, error) {
	*r.gen++
	return &subnetLikeOutput{Tag: r.Tag, ID: fmt.Sprintf("gen-%d", *r.gen)}, nil
}

func (r *pinnedResource) Read(
	_ context.Context, _ any, prior Prior[pinnedResource, *subnetLikeOutput, any],
) (*subnetLikeOutput, error) {
	if prior.Outputs == nil {
		return nil, ErrNotFound
	}
	return prior.Outputs, nil
}

func (r *pinnedResource) Update(
	_ context.Context, _ any, _ Prior[pinnedResource, *subnetLikeOutput, any],
) (*subnetLikeOutput, error) {
	return nil, errors.New("pinnedResource update should never run")
}

func (r *pinnedResource) Delete(
	_ context.Context, _ any, _ Prior[pinnedResource, *subnetLikeOutput, any],
) error {
	return nil
}

func pinnedResourceDefinition() ResourceDefinition[pinnedResource, *subnetLikeOutput, any] {
	return ResourceDefinition[pinnedResource, *subnetLikeOutput, any]{
		SchemaVersion: 1,
		Replace: Replacement[pinnedResource, *subnetLikeOutput, any]{
			Fields: []AnyInputField[pinnedResource]{
				InputField(func(input *pinnedResource) *string { return &input.Tag }),
			},
		},
	}
}

// Pending replacement inputs can resolve unchanged within the same apply.
func TestUpdateKeepsDependentReplacementInputPending(t *testing.T) {
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"subnet": MakeResource[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "cascade-update"), libs)

	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "1"},
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "2"},
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionUpdate, findStep(t, plan, "resource.a").Decision)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionReplace, inst.Decision)
	require.Contains(t, inst.UnresolvedInputs, "ref")
	require.Empty(t, inst.ReplacementReasons)
	require.Equal(t, []string{"ref"}, inst.PendingReplacementReasons)
	require.Equal(t, []Decision{DecisionNoOp, DecisionUpdate, DecisionReplace}, inst.AllowedDecisions)

	_, err = planAndApplyExisting(second, plan)
	require.NoError(t, err)
}

// A replace regenerates the object, so its prior outputs are not
// seeded: a downstream reader of a replace-marked field stays pending
// and plans its own replace, then applies with the fresh value.
func TestReplaceSuppressesPriorOutputs(t *testing.T) {
	var gen int64
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"pinned": MakeResourceWith[pinnedResource, *subnetLikeOutput, any](
					pinnedResourceDefinition(),
					func() *pinnedResource { return &pinnedResource{gen: &gen} },
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "replace-suppresses")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t, src, libs)

	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "1"},
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "2"},
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionReplace, findStep(t, plan, "resource.a").Decision)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionReplace, inst.Decision)
	require.Contains(t, inst.UnresolvedInputs, "ref")

	_, err = planAndApplyExisting(second, plan)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	ent := snap.Find("resource.it")
	require.NotNil(t, ent)
	require.Equal(t, map[string]any{"ref": "gen-2"}, ent.Inputs)
}

func TestCompositeArgumentsFollowReplacedResources(t *testing.T) {
	ubtest.Run(t, "testdata/ub/composite-refresh", func(_ string, src []byte) (string, []string) {
		var gen int64
		var updateErr error
		core := &Library{
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"pinned": MakeResourceWith[pinnedResource, *subnetLikeOutput, any](
					pinnedResourceDefinition(),
					func() *pinnedResource { return &pinnedResource{gen: &gen} },
				),
				"subnet": MakeResourceWith[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
					func() *subnetLike { return &subnetLike{updateErr: updateErr} },
				),
			},
		}
		inner := syntaxResourceComposite(t, "inner",
			ubtest.ReadValidFixture(t, "testdata/ub/plan-for-each", "composite-body"))
		inner.Libraries = map[string]*Library{"core": core}
		outer := syntaxResourceComposite(t, "outer",
			ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "forward-child"))
		w := &Library{Name: "w", ResourceComposites: map[string]*CompositeType{
			"inner": inner, "outer": outer,
		}}
		outer.Libraries = map[string]*Library{"w": w}
		info := state.FactoryInfo{Name: "test-stack"}
		libs := map[string]*Library{"core": core, "w": w}
		exec := planTestExecutor(t, string(src), libs, newStateStore(t), info)
		exec.Parallelism = 2
		exec.Inputs = map[string]any{"t": "one"}
		applyOnce(t, exec)

		var got strings.Builder
		exec.Inputs["t"] = "two"
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		for _, step := range plan.Steps {
			fmt.Fprintln(&got, step.Address, step.Decision, step.Inputs, step.UnresolvedInputs)
		}
		_, applyErr := planAndApplyExisting(exec, plan)
		fmt.Fprintln(&got, "apply", applyErr)
		snap, err := exec.Store.Current(t.Context())
		require.NoError(t, err)
		next, err := exec.Plan(t.Context())
		require.NoError(t, err)
		for _, step := range next.Steps {
			entry := snap.Find(step.Address)
			require.NotNil(t, entry)
			fmt.Fprintln(&got, step.Address, entry.Inputs, entry.Outputs, step.Decision)
		}
		if applyErr != nil {
			return got.String(), nil
		}

		updateErr = errors.New("child update failed")
		exec.Inputs["t"] = "three"
		_, err = planAndApply(exec)
		require.ErrorIs(t, err, updateErr)
		fmt.Fprintln(&got, err)
		partial, err := exec.Store.Current(t.Context())
		require.NoError(t, err)
		fmt.Fprintln(&got, "after failure", partial.Find("resource.a").Outputs)
		updateErr = nil
		retry, err := exec.Plan(t.Context())
		require.NoError(t, err)
		_, err = planAndApplyExisting(exec, retry)
		require.NoError(t, err)
		final, err := exec.Store.Current(t.Context())
		require.NoError(t, err)
		for _, step := range retry.Steps {
			if !step.Composite {
				fmt.Fprintln(&got, step.Address, step.Decision,
					partial.Find(step.Address).Inputs, final.Find(step.Address).Inputs)
			}
		}
		return got.String(), nil
	})
}

// A composite's outputs are evaluated during the walk from what its
// internals seeded, so a reader of a composite output diffs a real
// value: an unchanged stack plans no-op instead of replacing the
// reader on every plan.
func TestCompositeOutputsSeedAtPlan(t *testing.T) {
	composite := syntaxResourceComposite(t, "net",
		ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "composite-net"))
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"subnet": MakeResource[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
		"w": {
			Name: "w",
			ResourceComposites: map[string]*CompositeType{
				"net": composite,
			},
		},
	}
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	src := ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "composite-output-seed")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t, src, libs)
	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionNoOp, inst.Decision)
	require.Empty(t, inst.UnresolvedInputs)
	require.Equal(t, "subnet-1", inst.Inputs["ref"])
}

// A composite output reading an internal about to be replaced stays
// pending: the suppression of the internal's prior outputs reaches
// through the boundary, so the reader plans its own replace and
// applies with the fresh value.
func TestCompositeOutputPendingWhenInternalReplaces(t *testing.T) {
	var gen int64
	composite := syntaxResourceComposite(t, "net",
		ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "composite-pinned"))
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"pinned": MakeResourceWith[pinnedResource, *subnetLikeOutput, any](
					pinnedResourceDefinition(),
					func() *pinnedResource { return &pinnedResource{gen: &gen} },
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
		"w": {
			Name: "w",
			ResourceComposites: map[string]*CompositeType{
				"net": composite,
			},
		},
	}
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	src := ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "composite-pending")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t, src, libs)
	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "1"},
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
		Inputs: map[string]any{"t": "2"},
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionReplace,
		findStep(t, plan, "resource.x/resource.p").Decision)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionReplace, inst.Decision)
	require.Contains(t, inst.UnresolvedInputs, "ref")

	_, err = planAndApplyExisting(second, plan)
	require.NoError(t, err)
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	ent := snap.Find("resource.it")
	require.NotNil(t, ent)
	require.Equal(t, map[string]any{"ref": "gen-2"}, ent.Inputs)
}

// A slash inside an instance key is not a nesting delimiter.
func TestForEachKeyWithSlashSeedsPriorOutputs(t *testing.T) {
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"subnet": MakeResource[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "foreach-key-slash"), libs)

	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionNoOp, findStep(t, plan, `resource.x['a/b']`).Decision)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionNoOp, inst.Decision)
	require.Empty(t, inst.UnresolvedInputs)
	require.Equal(t, "subnet-1", inst.Inputs["ref"])
}

// Each instance of a @for-each composite seeds its own outputs at its
// keyed address, so a reader of one instance's output diffs a real
// value on the second plan.
func TestForEachCompositeOutputsSeedAtPlan(t *testing.T) {
	composite := syntaxResourceComposite(t, "net",
		ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "composite-net"))
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"subnet": MakeResource[subnetLike, *subnetLikeOutput, any](
					testResourceDefinition[subnetLike, *subnetLikeOutput, any](),
				),
				"instance": MakeResource[instanceLike, *instanceLikeOutput, any](instanceLikeDefinition()),
			},
		},
		"w": {
			Name: "w",
			ResourceComposites: map[string]*CompositeType{
				"net": composite,
			},
		},
	}
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	src := ubtest.ReadValidFixture(t, "testdata/ub/plan-seed", "foreach-composite-output")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	g, syntaxSource := syntaxDAGAndBody(t, src, libs)
	applyOnce(t, &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	})

	second := &Executor{
		DAG: g, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: stack,
	}
	plan, err := second.Plan(context.Background())
	require.NoError(t, err)
	inst := findStep(t, plan, "resource.it")
	require.Equal(t, DecisionNoOp, inst.Decision)
	require.Empty(t, inst.UnresolvedInputs)
	require.Equal(t, "subnet-1", inst.Inputs["ref"])
}
