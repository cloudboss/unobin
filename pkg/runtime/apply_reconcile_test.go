package runtime

import (
	"context"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestReconcileTargets(t *testing.T) {
	res := func(addr string, dec Decision) PlanStep {
		return PlanStep{Address: addr, Kind: NodeResource, Decision: dec}
	}
	tests := []struct {
		name  string
		steps []PlanStep
		deps  map[string][]string
		prior *state.Snapshot
		want  []string
	}{
		{
			name:  "create with resource dependency",
			steps: []PlanStep{res("a", DecisionCreate), res("b", DecisionCreate)},
			deps:  map[string][]string{"b": {"a"}},
			want:  []string{"a"},
		},
		{
			name:  "sink create with no dependencies",
			steps: []PlanStep{res("a", DecisionCreate)},
			deps:  nil,
			want:  nil,
		},
		{
			name:  "no-op dependency of a create is re-read",
			steps: []PlanStep{res("a", DecisionNoOp), res("b", DecisionCreate)},
			deps:  map[string][]string{"b": {"a"}},
			want:  []string{"a"},
		},
		{
			name: "action dependency is excluded",
			steps: []PlanStep{
				res("b", DecisionCreate),
				{Address: "x", Kind: NodeAction, Decision: DecisionRerun},
			},
			deps: map[string][]string{"b": {"x"}},
			want: nil,
		},
		{
			name: "composite call site dependency is excluded",
			steps: []PlanStep{
				res("b", DecisionCreate),
				{Address: "c", Kind: NodeResource, Decision: DecisionCreate, Composite: true},
			},
			deps: map[string][]string{"b": {"c"}},
			want: nil,
		},
		{
			name:  "resource destroy reconciles retained dependency",
			steps: []PlanStep{res("a", DecisionNoOp), res("d", DecisionDestroy)},
			deps:  map[string][]string{"d": {"a"}},
			want:  []string{"a"},
		},
		{
			name: "already-gone destroy does not reconcile",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "d", Kind: NodeResource, Decision: DecisionDestroy, AlreadyGone: true},
			},
			deps: map[string][]string{"d": {"a"}},
			want: nil,
		},
		{
			name: "composite and action destroys do not reconcile",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "c", Kind: NodeResource, Decision: DecisionDestroy, Composite: true},
				{Address: "act", Kind: NodeAction, Decision: DecisionDestroy},
			},
			deps: map[string][]string{"c": {"a"}, "act": {"a"}},
			want: nil,
		},
		{
			name: "destroy collapses prior edges through removed intermediate",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "act", Kind: NodeAction, Decision: DecisionDestroy},
				res("d", DecisionDestroy),
			},
			prior: &state.Snapshot{
				Entries: []*state.Entry{
					{Address: "a", Category: string(NodeResource)},
					{Address: "act", Category: string(NodeAction), DependsOn: []string{"a"}},
					{Address: "d", Category: string(NodeResource), DependsOn: []string{"act"}},
				},
			},
			want: []string{"a"},
		},
		{
			name: "update reconciles dropped prior dependency",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				res("c", DecisionCreate),
				res("b", DecisionUpdate),
			},
			deps: map[string][]string{"b": {"c"}},
			prior: &state.Snapshot{
				Entries: []*state.Entry{
					{Address: "a", Category: string(NodeResource)},
					{Address: "b", Category: string(NodeResource), DependsOn: []string{"a"}},
				},
			},
			want: []string{"c", "a"},
		},
		{
			name:  "destroyed dependency is not reconciled",
			steps: []PlanStep{res("b", DecisionCreate), res("g", DecisionDestroy)},
			deps:  map[string][]string{"b": {"g"}},
			want:  nil,
		},
		{
			name: "two changed steps share a dependency",
			steps: []PlanStep{
				res("a", DecisionCreate), res("b", DecisionCreate), res("c", DecisionCreate),
			},
			deps: map[string][]string{"b": {"a"}, "c": {"a"}},
			want: []string{"a"},
		},
		{
			name:  "no changed steps",
			steps: []PlanStep{res("a", DecisionNoOp)},
			deps:  nil,
			want:  nil,
		},
		{
			name:  "update mutator",
			steps: []PlanStep{res("a", DecisionNoOp), res("b", DecisionUpdate)},
			deps:  map[string][]string{"b": {"a"}},
			want:  []string{"a"},
		},
		{
			name:  "replace mutator",
			steps: []PlanStep{res("a", DecisionNoOp), res("b", DecisionReplace)},
			deps:  map[string][]string{"b": {"a"}},
			want:  []string{"a"},
		},
		{
			name: "action rerun mutator with resource dependency",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "act", Kind: NodeAction, Decision: DecisionRerun},
			},
			deps: map[string][]string{"act": {"a"}},
			want: []string{"a"},
		},
		{
			name: "data read is not a mutator",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "d", Kind: NodeDataSource, Decision: DecisionRead},
			},
			deps: map[string][]string{"d": {"a"}},
			want: nil,
		},
		{
			name: "skipped action is not a mutator",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "act", Kind: NodeAction, Decision: DecisionSkip},
			},
			deps: map[string][]string{"act": {"a"}},
			want: nil,
		},
		{
			name:  "dependency missing from steps",
			steps: []PlanStep{res("b", DecisionCreate)},
			deps:  map[string][]string{"b": {"ghost"}},
			want:  nil,
		},
		{
			name:  "multiple dependencies keep dependency order",
			steps: []PlanStep{res("a1", DecisionNoOp), res("a2", DecisionNoOp), res("b", DecisionCreate)},
			deps:  map[string][]string{"b": {"a1", "a2"}},
			want:  []string{"a1", "a2"},
		},
		{
			name: "mixed dependencies keep only the resource",
			steps: []PlanStep{
				res("a", DecisionNoOp),
				{Address: "act", Kind: NodeAction, Decision: DecisionRerun},
				res("b", DecisionCreate),
			},
			deps: map[string][]string{"b": {"act", "a"}},
			want: []string{"a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pf := &PlanFile{Steps: tt.steps}
			got := reconcileTargets(pf, tt.deps, tt.prior)
			require.Equal(t, tt.want, got)
			// The result is order-deterministic, so repeated calls return
			// the identical slice.
			for range 5 {
				require.Equal(t, tt.want, reconcileTargets(pf, tt.deps, tt.prior))
			}
		})
	}
}

func findEntry(t *testing.T, snap *state.Snapshot, addr string) *state.Entry {
	t.Helper()
	for _, e := range snap.Entries {
		if e.Address == addr {
			return e
		}
	}
	t.Fatalf("entry %q not found in snapshot", addr)
	return nil
}

func TestApplyReconcilesMutatedDependency(t *testing.T) {
	var c resourceCounters
	store := newStateStore(t)
	libs := resourceModules(&c)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	// A sibling-induced side effect is modeled as a live Read returning a
	// different size than the resource was created with.
	c.readFn = func(prior any) (any, error) {
		m, _ := prior.(map[string]any)
		out := map[string]any{}
		maps.Copy(out, m)
		out["size"] = int64(99)
		return out, nil
	}

	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", "dependency"), libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	}
	applyOnce(t, exec)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	a := findEntry(t, snap, "resource.a")
	b := findEntry(t, snap, "resource.b")
	require.EqualValues(t, 99, a.Outputs["size"],
		"the dependency is re-read after apply and its settled output reaches state")
	require.EqualValues(t, 1, b.Outputs["size"],
		"the sink is not re-read, so its applied output stands")
}

func TestApplyReconciledValueReachesOutputs(t *testing.T) {
	var c resourceCounters
	store := newStateStore(t)
	libs := resourceModules(&c)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	c.readFn = func(prior any) (any, error) {
		m, _ := prior.(map[string]any)
		out := map[string]any{}
		maps.Copy(out, m)
		out["size"] = int64(99)
		return out, nil
	}

	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", "dependency-output"), libs)
	res := applyOnce(t, &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	})
	require.EqualValues(t, 99, res.Outputs["a-size"],
		"a stack output reads the reconciled value, not the one captured at apply")
}

func TestApplyReconcilesNestedForEachOutputs(t *testing.T) {
	var counters resourceCounters
	libraries := resourceModules(&counters)
	counters.readFn = func(prior any) (any, error) {
		out := maps.Clone(prior.(map[string]any))
		out["size"] = int64(99)
		return out, nil
	}
	fixture := func(name string) string {
		return ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", name)
	}
	libraries["nested"] = &Library{
		Name: "nested",
		ResourceComposites: map[string]*CompositeType{
			"inner": syntaxResourceComposite(t, "inner", fixture("inner")),
			"outer": syntaxResourceComposite(t, "outer", fixture("outer")),
		},
	}
	libraries["nested"].ResourceComposites["inner"].Libraries =
		map[string]*Library{"core": libraries["core"]}
	libraries["nested"].ResourceComposites["outer"].Libraries =
		map[string]*Library{"nested": libraries["nested"]}
	store := newStateStore(t)
	factory := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	executor := applyPlanTestExecutor(t, fixture("for-each"), libraries, store, factory)
	result := applyOnce(t, executor)
	assert.Equal(t, map[string]any{"first": int64(99), "second": int64(99)}, result.Outputs)
	snapshot, err := store.Current(t.Context())
	require.NoError(t, err)
	for _, address := range []string{
		"resource.group['one']", "resource.group['one']/resource.child",
		"resource.group['two']", "resource.group['two']/resource.child",
	} {
		entry := findEntry(t, snapshot, address)
		assert.Equal(t, map[string]any{"size": int64(99)}, entry.Outputs, address)
	}
}

func TestApplyReconcilesPreExistingDependency(t *testing.T) {
	ctx := context.Background()
	var c resourceCounters
	store := newStateStore(t)
	libs := resourceModules(&c)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	// Apply one resource on its own.
	dagA, syntaxA := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", "one-resource"), libs)
	applyOnce(t, &Executor{
		DAG:          dagA,
		SyntaxSource: syntaxA,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	})

	// Add a second resource that depends on the first. The plan reads the
	// first as an unchanged no-op; only after the plan does its live Read
	// start returning a mutated value, modeling the new dependent's side
	// effect at apply time.
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", "dependency"), libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        store,
		Factory:      stack,
	}
	plan, err := exec.Plan(ctx)
	require.NoError(t, err)
	c.readFn = func(prior any) (any, error) {
		m, _ := prior.(map[string]any)
		out := map[string]any{}
		maps.Copy(out, m)
		if out["name"] == "a" {
			out["size"] = int64(99)
		}
		return out, nil
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	_, err = exec.ApplyPlan(ctx, pf)
	require.NoError(t, err)

	require.EqualValues(t, 0, c.updates,
		"the pre-existing dependency stays a no-op, so no update runs")
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	a := findEntry(t, snap, "resource.a")
	require.EqualValues(t, 99, a.Outputs["size"],
		"a no-op dependency of a newly created resource is still reconciled")
}

func TestApplyReconcileFailureKeepsAppliedOutputs(t *testing.T) {
	tests := []struct {
		name   string
		readFn func(prior any) (any, error)
	}{
		{
			name:   "read error",
			readFn: func(any) (any, error) { return nil, context.DeadlineExceeded },
		},
		{
			name:   "resource reports absent",
			readFn: func(any) (any, error) { return nil, ErrNotFound },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c resourceCounters
			store := newStateStore(t)
			libs := resourceModules(&c)
			stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
			c.readFn = tt.readFn

			dag, syntaxSource := syntaxDAGAndBody(t,
				ubtest.ReadValidFixture(t, "testdata/ub/apply-reconcile", "dependency"), libs)
			exec := &Executor{
				DAG:          dag,
				SyntaxSource: syntaxSource,
				Libraries:    libs,
				Store:        store,
				Factory:      stack,
			}
			_, err := planAndApply(exec)
			require.NoError(t, err, "a reconcile read failure does not fail the apply")

			snap, err := store.Current(t.Context())
			require.NoError(t, err)
			a := findEntry(t, snap, "resource.a")
			require.EqualValues(t, 1, a.Outputs["size"],
				"a resource whose reconcile read failed keeps its applied output")
		})
	}
}
