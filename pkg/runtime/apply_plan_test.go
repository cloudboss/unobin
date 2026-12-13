package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func TestSavedPlanInputsAndResources(t *testing.T) {
	info := state.FactoryInfo{Name: "test", Version: "v0", ContentRevision: "c0"}
	var got strings.Builder
	src := executorFixture(t, "executor-input-flows-to-action")
	exec := executorTestExecutor(t, src, testModules(), newStateStore(t), info)
	exec.Inputs = map[string]any{"name": "reviewed"}
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	exec.Inputs = map[string]any{"name": "unreviewed"}
	_, err = planAndApplyExisting(exec, plan)
	fmt.Fprintln(&got, err)
	exec.Inputs = nil
	result, err := planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	fmt.Fprintln(&got, result.Outputs)
	exec.Inputs = plan.Inputs
	plan, err = exec.Plan(t.Context())
	require.NoError(t, err)
	findStep(t, plan, "action.greet").Inputs["echo"] = "unexpected"
	_, err = planAndApplyExisting(exec, plan)
	fmt.Fprintln(&got, err)

	c := &resourceCounters{}
	src = planFixture(t, "plan-create-for-fresh-resource")
	store := &revisionCountingBackend{Backend: newStateStore(t)}
	exec = planTestExecutor(t, src, resourceModules(c), store, info)
	applyOnce(t, exec)
	fmt.Fprintln(&got, "plan and apply reads", store.reads)
	store.reads = 0
	_, err = exec.Refresh(t.Context())
	require.NoError(t, err)
	fmt.Fprintln(&got, "refresh reads", store.reads)
	plan, err = exec.Plan(t.Context())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.one")
	wrong := *step
	wrong.Kind = NodeAction
	for _, steps := range [][]*PlanStep{nil, {&wrong}, {step, step}} {
		plan.Steps = steps
		_, applyErr := planAndApplyExisting(exec, plan)
		snap, err := exec.Store.Current(t.Context())
		require.NoError(t, err)
		fmt.Fprintln(&got, applyErr, snap.Find("resource.one") != nil, c.deletes)
	}
	want, err := os.ReadFile("testdata/saved-plan-resources.txt")
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func applyPlanTestExecutor(
	t *testing.T,
	src string,
	libs map[string]*Library,
	store state.Backend,
	factory state.FactoryInfo,
) *Executor {
	t.Helper()
	dag, syntaxSource := syntaxDAGAndBody(t, src, libs)
	return &Executor{
		DAG: dag, SyntaxSource: syntaxSource, Libraries: libs, Store: store, Factory: factory,
	}
}

func applyPlanFixture(t testing.TB, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/apply-plan", name)
}

// deleteOrder records the order resources were deleted in, so a test
// can confirm destroys ran in reverse dependency order.
type deleteOrder struct {
	mu     sync.Mutex
	order  []string
	update func(string) error
}

type orderResource struct {
	Name string
	Dep  string

	rec *deleteOrder
}

type orderResourceOutput struct {
	ID   string
	Name string
}

func (r *orderResource) Create(_ context.Context, _ any) (*orderResourceOutput, error) {
	return &orderResourceOutput{ID: "id-" + r.Name, Name: r.Name}, nil
}

func (r *orderResource) Read(
	_ context.Context, _ any, prior Prior[orderResource, *orderResourceOutput, any],
) (*orderResourceOutput, error) {
	return prior.Outputs, nil
}

func (r *orderResource) Update(
	_ context.Context, _ any, prior Prior[orderResource, *orderResourceOutput, any],
) (*orderResourceOutput, error) {
	if r.rec != nil && r.rec.update != nil {
		if err := r.rec.update(r.Name); err != nil {
			return nil, err
		}
	}
	return prior.Outputs, nil
}

func (r *orderResource) Delete(
	_ context.Context, _ any, _ Prior[orderResource, *orderResourceOutput, any],
) error {
	r.rec.mu.Lock()
	r.rec.order = append(r.rec.order, r.Name)
	r.rec.mu.Unlock()
	return nil
}

func orderModules(rec *deleteOrder) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[orderResource, *orderResourceOutput, any](
					testResourceDefinition[orderResource, *orderResourceOutput, any](),
					func() *orderResource { return &orderResource{rec: rec} },
				),
			},
		},
	}
}

func bindingChangeModules(oldC, newC *resourceCounters) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"old": MakeResourceWith[countingResource, *countingResourceOutput, any](
					countingResourceDefinition(),
					func() *countingResource { return &countingResource{counters: oldC} },
				),
				"new": MakeResourceWith[countingResource, *countingResourceOutput, any](
					countingResourceDefinition(),
					func() *countingResource { return &countingResource{counters: newC} },
				),
			},
		},
	}
}

func aliasChangeModules(oldC, newC *resourceCounters) map[string]*Library {
	const libraryPath = "example.com/shared"
	return map[string]*Library{
		"old": LibraryWithPath(&Library{
			Name: "old",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[countingResource, *countingResourceOutput, any](
					countingResourceDefinition(),
					func() *countingResource { return &countingResource{counters: oldC} },
				),
			},
		}, libraryPath),
		"new": LibraryWithPath(&Library{
			Name: "new",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[countingResource, *countingResourceOutput, any](
					countingResourceDefinition(),
					func() *countingResource { return &countingResource{counters: newC} },
				),
			},
		}, libraryPath),
	}
}

type countedAction struct {
	Echo string
	runs *int64
}

func (a *countedAction) Run(_ context.Context, _ any) (any, error) {
	atomic.AddInt64(a.runs, 1)
	return map[string]any{"echo": a.Echo}, nil
}

func actionBindingChangeModules(oldRuns, newRuns *int64) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Actions: map[string]ActionRegistration{
				"old": MakeActionWith[countedAction, any, any](
					func() *countedAction { return &countedAction{runs: oldRuns} },
				),
				"new": MakeActionWith[countedAction, any, any](
					func() *countedAction { return &countedAction{runs: newRuns} },
				),
			},
		},
	}
}

func TestResourceBindingChangeReplacesResource(t *testing.T) {
	oldC := &resourceCounters{}
	newC := &resourceCounters{}
	libs := bindingChangeModules(oldC, newC)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "resource-binding-change-replaces-resource-1")
	newSrc := applyPlanFixture(t, "resource-binding-change-replaces-resource-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.one")
	require.Equal(t, DecisionReplace, step.Decision)
	require.Equal(t, &state.Binding{Alias: "core", Export: "old"}, step.PriorBinding)
	require.Equal(t, &state.Binding{Alias: "core", Export: "new"}, step.Binding)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	_, err = exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.EqualValues(t, 1, oldC.deletes)
	require.EqualValues(t, 1, newC.creates)
	require.EqualValues(t, 0, oldC.updates)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	ent := snap.Find("resource.one")
	require.NotNil(t, ent)
	require.Equal(t, &state.Binding{Alias: "core", Export: "new"}, ent.Binding)
}

func TestActionBindingChangeRerunsAction(t *testing.T) {
	var oldRuns int64
	var newRuns int64
	libs := actionBindingChangeModules(&oldRuns, &newRuns)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "action-binding-change-reruns-action-1")
	newSrc := applyPlanFixture(t, "action-binding-change-reruns-action-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "action.one")
	require.Equal(t, DecisionRerun, step.Decision)
	applyOnce(t, exec)
	require.EqualValues(t, 1, oldRuns)
	require.EqualValues(t, 1, newRuns)
}

func TestResourceAliasChangeCurrentReadNoOps(t *testing.T) {
	oldC := &resourceCounters{}
	newC := &resourceCounters{}
	libs := aliasChangeModules(oldC, newC)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "resource-alias-change-current-read-1")
	newSrc := applyPlanFixture(t, "resource-alias-change-current-read-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, map[string]*Library{"new": libs["new"]}, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.one")
	require.Equal(t, DecisionNoOp, step.Decision)
	require.Nil(t, step.PriorBinding)
	require.EqualValues(t, 1, newC.reads)

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.EqualValues(t, 1, oldC.creates)
	require.EqualValues(t, 0, oldC.deletes)
	require.EqualValues(t, 0, newC.creates)
	require.EqualValues(t, 0, newC.deletes)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	ent := snap.Find("resource.one")
	require.NotNil(t, ent)
	require.Equal(t, &state.Binding{
		Alias:       "new",
		LibraryPath: "example.com/shared",
		Export:      "thing",
	}, ent.Binding)
}

func TestAliasChangeResolvesBothBindings(t *testing.T) {
	initial := applyPlanFixture(t, "resource-alias-change-current-read-1")
	ubtest.Run(t, "testdata/ub/alias-config", func(name string, src []byte) (string, []string) {
		var got strings.Builder
		missing := func(any) (any, error) { return nil, ErrNotFound }
		for _, scenario := range []string{
			"current", "prior", "absent", "unavailable", "unapproved", "changed",
			"unrecorded", "pending", "forced-create", "different-alias", "renamed", "hidden",
		} {
			old, current := &resourceCounters{}, &resourceCounters{}
			if scenario != "current" {
				current.readFn = missing
			}
			switch scenario {
			case "absent":
				old.readFn = missing
			case "unavailable":
				old.readFn = func(any) (any, error) { return nil, errors.New("read denied") }
			case "unrecorded", "forced-create", "hidden":
				if name == "valid/known" {
					continue
				}
			}
			libs := aliasChangeModules(old, current)
			configs := configuredLibraries()
			libs["base"] = configs["base"]
			for _, alias := range []string{"old", "new"} {
				libs[alias].Configuration = configs["fix"].Configuration
			}
			store := newStateStore(t)
			info := state.FactoryInfo{Name: "test-stack"}
			first := initial
			if scenario == "renamed" {
				first = applyPlanFixture(t, "alias-before-rename")
			}
			applyOnce(t, planTestExecutor(t, first, libs, store, info))
			info.ContentRevision = "new"
			exec := planTestExecutor(t, string(src), libs, store, info)
			plan, err := exec.Plan(t.Context())
			if err == nil {
				step := findStep(t, plan, "resource.one")
				target, err := step.PriorTargetConfiguration.PublicMap()
				require.NoError(t, err)
				fmt.Fprintln(&got, scenario, step.Decision, step.AllowedDecisions,
					step.ReplacementReasons, step.PendingReplacementReasons, target)
				switch scenario {
				case "unapproved":
					step.AllowedDecisions = []Decision{DecisionCreate}
				case "unrecorded", "hidden":
					if scenario == "hidden" {
						step.Binding = step.PriorBinding
					}
					step.PriorBinding = nil
					step.PriorTargetConfiguration = nil
				case "pending":
					step.PriorTargetConfiguration = &state.Projection{
						Kind:    state.ProjectionPending,
						Allowed: []state.Classification{state.ClassificationPublic},
						Prerequisites: []state.Prerequisite{
							{Address: "resource.src", View: "desired"},
						},
					}
				case "forced-create":
					step.Decision = DecisionCreate
				case "different-alias":
					step.PriorBinding = &state.Binding{Alias: "other", Export: "thing"}
				case "changed":
					step.PriorTargetConfiguration, err = state.ProjectPublicMap(
						map[string]any{"endpoint": "different"},
					)
					require.NoError(t, err)
				}
			}
			if err == nil {
				_, err = planAndApplyExisting(exec, plan)
			}
			snap, readErr := store.Current(t.Context())
			require.NoError(t, readErr)
			entry := snap.Find("resource.one")
			require.NotNil(t, entry)
			config, readErr := entry.Configuration.PublicMap()
			require.NoError(t, readErr)
			fmt.Fprintln(&got, scenario, "old", old.reads, old.deletes,
				"new", current.reads, current.creates, current.updates,
				"saved", entry.Binding.Alias, config, err)
		}
		return got.String(), nil
	})
}

func TestResourceAliasChangePriorReadReplaces(t *testing.T) {
	oldC := &resourceCounters{}
	newC := &resourceCounters{
		readFn: func(any) (any, error) { return nil, ErrNotFound },
	}
	libs := aliasChangeModules(oldC, newC)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "resource-alias-change-current-read-1")
	newSrc := applyPlanFixture(t, "resource-alias-change-current-read-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.one")
	require.Equal(t, DecisionReplace, step.Decision)
	require.Equal(t, &state.Binding{
		Alias:       "old",
		LibraryPath: "example.com/shared",
		Export:      "thing",
	}, step.PriorBinding)
	require.EqualValues(t, 1, newC.reads)
	require.EqualValues(t, 1, oldC.reads)

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.EqualValues(t, 1, oldC.deletes)
	require.EqualValues(t, 1, newC.creates)
}

func TestResourceAliasChangeCreatesWhenBothReadsMiss(t *testing.T) {
	oldC := &resourceCounters{
		readFn: func(any) (any, error) { return nil, ErrNotFound },
	}
	newC := &resourceCounters{
		readFn: func(any) (any, error) { return nil, ErrNotFound },
	}
	libs := aliasChangeModules(oldC, newC)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "resource-alias-change-current-read-1")
	newSrc := applyPlanFixture(t, "resource-alias-change-current-read-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.one")
	require.Equal(t, DecisionCreate, step.Decision)
	require.Nil(t, step.PriorBinding)
	require.EqualValues(t, 1, newC.reads)
	require.EqualValues(t, 1, oldC.reads)

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.EqualValues(t, 0, oldC.deletes)
	require.EqualValues(t, 1, newC.creates)
}

func TestResourceAliasChangeMissingPriorBindingExplainsRecovery(t *testing.T) {
	oldC := &resourceCounters{}
	newC := &resourceCounters{
		readFn: func(any) (any, error) { return nil, ErrNotFound },
	}
	libs := aliasChangeModules(oldC, newC)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	oldSrc := applyPlanFixture(t, "resource-alias-change-current-read-1")
	newSrc := applyPlanFixture(t, "resource-alias-change-current-read-2")
	applyOnce(t, applyPlanTestExecutor(t, oldSrc, libs, store, stack))

	exec := applyPlanTestExecutor(t, newSrc, map[string]*Library{"new": libs["new"]}, store, stack)
	_, err := exec.Plan(context.Background())
	require.Error(t, err)
	require.ErrorContains(t, err, `library "old" is not imported`)
}

func TestDeleteWaitsForSuccessfulDetach(t *testing.T) {
	start := applyPlanFixture(t, "destroy-deletes-dependents-first")
	ubtest.Run(t, "testdata/ub/detach", func(_ string, src []byte) (string, []string) {
		var got strings.Builder
		for _, workers := range []int{1, 2} {
			rec := &deleteOrder{}
			libs := orderModules(rec)
			store := newStateStore(t)
			info := state.FactoryInfo{Name: "test-stack"}
			applyOnce(t, planTestExecutor(t, start, libs, store, info))
			before, err := store.Current(t.Context())
			require.NoError(t, err)
			require.Equal(t, []string{"resource.a"}, before.Find("resource.b").DependsOn)
			exec := planTestExecutor(t, string(src), libs, store, info)
			exec.Parallelism = workers
			for _, fail := range []bool{true, false} {
				rec.order = nil
				rec.update = func(name string) error {
					rec.mu.Lock()
					defer rec.mu.Unlock()
					rec.order = append(rec.order, "update "+name)
					if fail {
						return errors.New("still attached")
					}
					return nil
				}
				plan, err := exec.Plan(t.Context())
				require.NoError(t, err)
				bStep := findStep(t, plan, "resource.b")
				encoded, err := EncodePlan(plan)
				require.NoError(t, err)
				saved, err := DecodePlan(encoded)
				require.NoError(t, err)
				for _, node := range PlanGraph(saved, exec.DAG) {
					if node.Address == "resource.a" {
						fmt.Fprintln(&got, "waits for", node.DependsOn)
					}
				}
				if fail {
					bStep.DependsOn = nil
					_, err = planAndApplyExisting(exec, plan)
					fmt.Fprintln(&got, "incomplete", err, rec.order)
					bStep.DependsOn = []string{"resource.a"}
				}
				slices.Reverse(plan.Steps)
				_, applyErr := planAndApplyExisting(exec, plan)
				after, err := store.Current(t.Context())
				require.NoError(t, err)
				b := after.Find("resource.b")
				require.NotNil(t, b)
				fmt.Fprintln(&got, workers, rec.order, applyErr)
				fmt.Fprintln(&got, "retained a", after.Find("resource.a") != nil,
					"b", b.Inputs, b.DependsOn)
			}
		}
		return got.String(), nil
	})
}

func TestDetachThroughPriorDependencies(t *testing.T) {
	const old = "resource.item['old']"
	const keep = "resource.item['keep']"
	const use = "resource.use"
	steps := []PlanStep{
		destroyStep(old),
		{Address: keep, Kind: NodeResource, Decision: DecisionNoOp},
		{Address: use, Kind: NodeResource, Decision: DecisionReplace},
	}
	dag := newDAG(map[string][]string{"resource.item": nil, use: {"resource.item"}})
	prior := &state.Snapshot{Entries: []*state.Entry{
		{Address: old, Category: "resource"},
		{Address: keep, Category: "resource"},
		{Address: "action.link", Category: "action", DependsOn: []string{old}},
		{Address: use, Category: "resource", DependsOn: []string{"action.link", keep}},
	}}
	steps[2].DependsOn = deletionOrder(prior, map[string]bool{old: true})[use]
	g := buildStepGraph(&PlanFile{Steps: steps}, dag)
	persisted := persistedDependsOn(g, steps)
	var got strings.Builder
	fmt.Fprintln(&got, g.indegree)
	fmt.Fprintln(&got, g.dependents)
	fmt.Fprintln(&got, persisted)

	prior.Entries[2].DependsOn = []string{keep, old}
	prior.Entries[1].DependsOn = []string{old}
	prior.Entries[3].DependsOn = []string{"action.link", keep, old}
	both := map[string]bool{old: true, keep: true}
	fmt.Fprintln(&got, deletionOrder(prior, both))
	require.Equal(t, ubtest.ReadFixture(t, "testdata/detach-order.txt"), got.String())
}

func TestDestroyDeletesDependentsFirst(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	withBoth := applyPlanFixture(t, "destroy-deletes-dependents-first")
	exec := applyPlanTestExecutor(t, withBoth, libs, store, stack)
	_, err := planAndApply(exec)
	require.NoError(t, err)

	// Remove both from source so the next apply destroys them. b
	// depended on a, so b must be deleted before a.
	empty := applyPlanTestExecutor(t, `description: 'gone'`, libs, store, stack)
	_, err = planAndApply(empty)
	require.NoError(t, err)
	require.Equal(t, []string{"b", "a"}, rec.order)
}

// cfgCapture records the configuration value a cfgResource was handed
// at delete time, so a test can confirm destroy used the right one.
type cfgCapture struct {
	deleteCfg      any
	deletePriorCfg any
	deleted        bool
	creates        int64
	updates        int64
}

type cfgResource struct {
	Name string

	capture *cfgCapture
}

type cfgResourceOutput struct {
	ID string
}

func (r *cfgResource) Create(
	_ context.Context,
	_ any,
) (*cfgResourceOutput, error) {
	atomic.AddInt64(&r.capture.creates, 1)
	return &cfgResourceOutput{ID: "id-" + r.Name}, nil
}

func (r *cfgResource) Read(
	_ context.Context,
	_ any,
	prior Prior[cfgResource, *cfgResourceOutput, any],
) (*cfgResourceOutput, error) {
	return prior.Outputs, nil
}

func (r *cfgResource) Update(
	_ context.Context,
	_ any,
	prior Prior[cfgResource, *cfgResourceOutput, any],
) (*cfgResourceOutput, error) {
	atomic.AddInt64(&r.capture.updates, 1)
	return prior.Outputs, nil
}

func (r *cfgResource) Delete(
	_ context.Context,
	config any,
	prior Prior[cfgResource, *cfgResourceOutput, any],
) error {
	r.capture.deleteCfg = config
	r.capture.deletePriorCfg = prior.Configuration
	r.capture.deleted = true
	return nil
}

func cfgResourceDefinition() ResourceDefinition[cfgResource, *cfgResourceOutput, any] {
	return ResourceDefinition[cfgResource, *cfgResourceOutput, any]{SchemaVersion: 1}
}

func cfgCapturingModules(capture *cfgCapture) map[string]*Library {
	return map[string]*Library{
		"aws": {
			Name: "aws",
			Configuration: &cfg.ConfigurationType[any]{
				New: func() any { return &endpointConfiguration{} },
			},
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[cfgResource, *cfgResourceOutput, any](
					cfgResourceDefinition(),
					func() *cfgResource { return &cfgResource{capture: capture} },
				),
			},
		},
	}
}

type configReplacementResource struct {
	Name string

	capture *cfgCapture
}

func (r *configReplacementResource) Create(
	_ context.Context,
	_ *runtimePlainConfiguration,
) (*cfgResourceOutput, error) {
	atomic.AddInt64(&r.capture.creates, 1)
	return &cfgResourceOutput{ID: "id-" + r.Name}, nil
}

func (r *configReplacementResource) Read(
	_ context.Context,
	_ *runtimePlainConfiguration,
	prior Prior[configReplacementResource, *cfgResourceOutput, *runtimePlainConfiguration],
) (*cfgResourceOutput, error) {
	return prior.Outputs, nil
}

func (r *configReplacementResource) Update(
	_ context.Context,
	_ *runtimePlainConfiguration,
	prior Prior[configReplacementResource, *cfgResourceOutput, *runtimePlainConfiguration],
) (*cfgResourceOutput, error) {
	atomic.AddInt64(&r.capture.updates, 1)
	return prior.Outputs, nil
}

func (r *configReplacementResource) Delete(
	_ context.Context,
	config *runtimePlainConfiguration,
	prior Prior[configReplacementResource, *cfgResourceOutput, *runtimePlainConfiguration],
) error {
	r.capture.deleteCfg = config
	r.capture.deletePriorCfg = prior.Configuration
	r.capture.deleted = true
	return nil
}

func configReplacementDefinition() ResourceDefinition[
	configReplacementResource,
	*cfgResourceOutput,
	*runtimePlainConfiguration,
] {
	return ResourceDefinition[
		configReplacementResource,
		*cfgResourceOutput,
		*runtimePlainConfiguration,
	]{
		SchemaVersion: 1,
		Replace: Replacement[
			configReplacementResource,
			*cfgResourceOutput,
			*runtimePlainConfiguration,
		]{
			ConfigurationFields: []AnyConfigurationField[*runtimePlainConfiguration]{
				ConfigurationField(func(config *runtimePlainConfiguration) *string {
					return &config.Endpoint
				}),
			},
		},
	}
}

func configReplacementModules(capture *cfgCapture) map[string]*Library {
	return map[string]*Library{
		"aws": {
			Name: "aws",
			Configuration: &cfg.ConfigurationType[*runtimePlainConfiguration]{
				New: func() *runtimePlainConfiguration { return &runtimePlainConfiguration{} },
			},
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[
					configReplacementResource,
					*cfgResourceOutput,
					*runtimePlainConfiguration,
				](
					configReplacementDefinition(),
					func() *configReplacementResource {
						return &configReplacementResource{capture: capture}
					},
				),
			},
		},
	}
}

func TestDestroyUsesCurrentAliasConfig(t *testing.T) {
	capture := &cfgCapture{}
	libs := cfgCapturingModules(capture)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	withResource := applyPlanFixture(t, "destroy-uses-current-alias-config")
	exec := applyPlanTestExecutor(t, withResource, libs, store, stack)
	_, err := planAndApply(exec)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Len(t, snap.Entries, 1)

	destroySource := `
library-configs: { aws: { endpoint: 'https://delete.example' } }
`
	empty := applyPlanTestExecutor(t, destroySource, libs, store, stack)
	_, err = planAndApply(empty)
	require.NoError(t, err)
	require.True(t, capture.deleted)
	require.Equal(t, "https://delete.example", endpointOf(capture.deleteCfg))

	snap, err = store.Current(t.Context())
	require.NoError(t, err)
	require.Empty(t, snap.Entries)
}

func TestCredentialOnlyConfigurationChangePersistsWithoutMutation(t *testing.T) {
	capture := &cfgCapture{}
	libs := cfgCapturingModules(capture)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	initial := applyPlanFixture(t, "destroy-uses-current-alias-config")
	applyOnce(t, applyPlanTestExecutor(t, initial, libs, store, stack))
	require.Equal(t, int64(1), atomic.LoadInt64(&capture.creates))

	changed := strings.ReplaceAll(initial, "create.example", "current.example")
	exec := applyPlanTestExecutor(t, changed, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.x")
	require.Equal(t, DecisionNoOp, step.Decision)
	priorCfg, err := step.PriorConfiguration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"endpoint": "https://create.example"}, priorCfg)
	curCfg, err := step.Configuration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"endpoint": "https://current.example"}, curCfg)

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.Equal(t, int64(1), atomic.LoadInt64(&capture.creates))
	require.Equal(t, int64(0), atomic.LoadInt64(&capture.updates))
	require.False(t, capture.deleted)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	savedCfg, err := snap.Find("resource.x").Configuration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"endpoint": "https://current.example"}, savedCfg)
}

func TestSelectedConfigurationChangeReplacesResource(t *testing.T) {
	capture := &cfgCapture{}
	libs := configReplacementModules(capture)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	initial := applyPlanFixture(t, "destroy-uses-current-alias-config")
	applyOnce(t, applyPlanTestExecutor(t, initial, libs, store, stack))

	changed := strings.ReplaceAll(initial, "create.example", "current.example")
	exec := applyPlanTestExecutor(t, changed, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	step := findStep(t, plan, "resource.x")
	require.Equal(t, DecisionReplace, step.Decision)
	require.Equal(t, []string{"endpoint"}, step.ReplacementReasons)

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.Equal(t, int64(2), atomic.LoadInt64(&capture.creates))
	require.Equal(t, int64(0), atomic.LoadInt64(&capture.updates))
	require.True(t, capture.deleted)
	require.Equal(t, "https://current.example", endpointOf(capture.deleteCfg))
	require.Equal(t, "https://create.example", endpointOf(capture.deletePriorCfg))
}

var errIncrementalResource = errors.New("intentional resource failure")

type incrementalResourceCounters struct {
	creates int64
	updates int64
	deletes int64
	readErr error
}

type incrementalResource struct {
	Name string
	Size int64

	counters *incrementalResourceCounters
}

type incrementalResourceOutput struct {
	ID   string
	Name string
	Size int64
}

func (r *incrementalResource) Create(
	_ context.Context,
	_ any,
) (*incrementalResourceOutput, error) {
	if r.Name == "fail-create" {
		return nil, errIncrementalResource
	}
	atomic.AddInt64(&r.counters.creates, 1)
	return &incrementalResourceOutput{ID: "fake-" + r.Name, Name: r.Name, Size: r.Size}, nil
}

func (r *incrementalResource) Read(
	_ context.Context, _ any, prior Prior[incrementalResource, *incrementalResourceOutput, any],
) (*incrementalResourceOutput, error) {
	if r.counters.readErr != nil {
		return nil, r.counters.readErr
	}
	return prior.Outputs, nil
}

func (r *incrementalResource) Update(
	_ context.Context, _ any, _ Prior[incrementalResource, *incrementalResourceOutput, any],
) (*incrementalResourceOutput, error) {
	if r.Size == 99 {
		return nil, errIncrementalResource
	}
	atomic.AddInt64(&r.counters.updates, 1)
	return &incrementalResourceOutput{ID: "fake-" + r.Name, Name: r.Name, Size: r.Size}, nil
}

func (r *incrementalResource) Delete(
	_ context.Context, _ any, _ Prior[incrementalResource, *incrementalResourceOutput, any],
) error {
	if r.Name == "fail-delete" {
		return errIncrementalResource
	}
	atomic.AddInt64(&r.counters.deletes, 1)
	return nil
}

func incrementalResourceDefinition() ResourceDefinition[
	incrementalResource,
	*incrementalResourceOutput,
	any,
] {
	return ResourceDefinition[incrementalResource, *incrementalResourceOutput, any]{
		SchemaVersion: 1,
		Replace: Replacement[incrementalResource, *incrementalResourceOutput, any]{
			Fields: []AnyInputField[incrementalResource]{
				InputField(func(input *incrementalResource) *string { return &input.Name }),
			},
		},
	}
}

func incrementalModules(c *incrementalResourceCounters) map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"inc": MakeResourceWith[incrementalResource, *incrementalResourceOutput, any](
					incrementalResourceDefinition(),
					func() *incrementalResource {
						return &incrementalResource{counters: c}
					},
				),
			},
		},
	}
}

func incrementalEntry(address, name string, size int64) *state.Entry {
	return &state.Entry{
		Address:       address,
		Composite:     false,
		Category:      "resource",
		Binding:       &state.Binding{Alias: "core", Export: "inc"},
		SchemaVersion: 1,
		Inputs:        map[string]any{"name": name, "size": size},
		Outputs: map[string]any{
			"id":   "fake-" + name,
			"name": name,
			"size": size,
		},
	}
}

func requireIncrementalOutputs(t *testing.T, ent *state.Entry, name string, size int64) {
	t.Helper()
	require.NotNil(t, ent)
	require.Equal(t, "fake-"+name, ent.Outputs["id"])
	require.Equal(t, name, ent.Outputs["name"])
	require.EqualValues(t, size, ent.Outputs["size"])
}

func seedIncrementalState(t *testing.T, store *local.Store, entries ...*state.Entry) {
	t.Helper()
	factory := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	snap := state.NewSnapshot(factory, store.Stack())
	snap.Entries = entries
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))
}

func applyIncrementalPlan(
	t *testing.T,
	store *local.Store,
	counters *incrementalResourceCounters,
	src string,
) error {
	t.Helper()
	libs := incrementalModules(counters)
	exec := applyPlanTestExecutor(t, src, libs, store,
		state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"})
	_, err := planAndApply(exec)
	return err
}

func TestPlanDestroyTearsDownEverything(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	src := applyPlanFixture(t, "plan-destroy-tears-down-everything")
	build := func(destroy bool) *Executor {
		exec := applyPlanTestExecutor(t, src, libs, store, stack)
		exec.Destroy = destroy
		return exec
	}
	_, err := planAndApply(build(false))
	require.NoError(t, err)

	// A destroy plan against the same source tears everything down in
	// reverse dependency order and evaluates no outputs.
	res, err := planAndApply(build(true))
	require.NoError(t, err)
	require.Equal(t, []string{"b", "a"}, rec.order)
	require.Empty(t, res.Outputs)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Empty(t, snap.Entries)
}

func applyStack(
	t *testing.T, store *local.Store, libs map[string]*Library,
	src string, inputs map[string]any,
) *ExecResult {
	t.Helper()
	exec := applyPlanTestExecutor(t, src, libs, store,
		state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"})
	exec.Inputs = inputs
	res, err := planAndApply(exec)
	require.NoError(t, err)
	return res
}

func destroyStack(
	t *testing.T, store *local.Store, libs map[string]*Library, src string,
) (*ExecResult, error) {
	t.Helper()
	exec := applyPlanTestExecutor(t, src, libs, store,
		state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"})
	exec.Destroy = true
	return planAndApply(exec)
}

func requireEmptyState(t *testing.T, store *local.Store) {
	t.Helper()
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Empty(t, snap.Entries)
}

func TestPlanDestroyMarksEveryEntryForDeletion(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	store := newStateStore(t)
	src := applyPlanFixture(t, "plan-destroy-marks-every-entry-for-deletion")
	applyStack(t, store, libs, src, nil)

	exec := applyPlanTestExecutor(t, src, libs, store,
		state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"})
	exec.Destroy = true
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.True(t, plan.Destroy)
	require.Len(t, plan.Steps, 3)
	for _, s := range plan.Steps {
		require.Equal(t, DecisionDestroy, s.Decision, s.Address)
	}
}

func TestPlanDestroyWithNoPriorStateIsEmpty(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	store := newStateStore(t)
	src := applyPlanFixture(t, "plan-destroy-with-no-prior-state-is-empty")

	res, err := destroyStack(t, store, libs, src)
	require.NoError(t, err)
	require.Empty(t, rec.order)
	require.Empty(t, res.Outputs)
	requireEmptyState(t, store)
}

func TestDestroyChainDeletesInReverseOrder(t *testing.T) {
	src := applyPlanFixture(t, "destroy-chain-deletes-in-reverse-order")
	// Run the whole cycle several times; the reverse order must be
	// byte-identical every time, not just usually.
	for range 10 {
		rec := &deleteOrder{}
		libs := orderModules(rec)
		store := newStateStore(t)
		applyStack(t, store, libs, src, nil)
		_, err := destroyStack(t, store, libs, src)
		require.NoError(t, err)
		require.Equal(t, []string{"c", "b", "a"}, rec.order)
		requireEmptyState(t, store)
	}
}

func TestDestroyForEachDeletesAllInstances(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	store := newStateStore(t)
	src := applyPlanFixture(t, "destroy-for-each-deletes-all-instances")
	applyStack(t, store, libs, src,
		map[string]any{"names": map[string]any{"alpha": "a", "beta": "b"}})
	_, err := destroyStack(t, store, libs, src)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"alpha", "beta"}, rec.order)
	requireEmptyState(t, store)
}

func TestDestroyComposite(t *testing.T) {
	rec := &deleteOrder{}
	libs := orderModules(rec)
	composite := syntaxResourceComposite(t, "box", applyPlanFixture(t, "destroy-composite-1"))
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name:               "w",
		ResourceComposites: map[string]*CompositeType{"box": composite},
	}
	store := newStateStore(t)
	src := applyPlanFixture(t, "destroy-composite-2")
	applyStack(t, store, libs, src, nil)

	// Before destroy there is the library-call record plus its internal leaf.
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Len(t, snap.Entries, 2)

	_, err = destroyStack(t, store, libs, src)
	require.NoError(t, err)
	require.Equal(t, []string{"alpha"}, rec.order)
	requireEmptyState(t, store)
}

func TestDestroyRemovesActionWithoutRunningIt(t *testing.T) {
	rec := &deleteOrder{}
	var runs int64
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[orderResource, *orderResourceOutput, any](
					testResourceDefinition[orderResource, *orderResourceOutput, any](),
					func() *orderResource { return &orderResource{rec: rec} },
				),
			},
			Actions: map[string]ActionRegistration{
				"echo": MakeActionWith[countingAction, any, any](
					func() *countingAction { return &countingAction{runs: &runs} },
				),
			},
		},
	}
	store := newStateStore(t)
	src := applyPlanFixture(t, "destroy-removes-action-without-running-it")
	applyStack(t, store, libs, src, nil)
	require.Equal(t, int64(1), atomic.LoadInt64(&runs))

	_, err := destroyStack(t, store, libs, src)
	require.NoError(t, err)
	require.Equal(t, int64(1), atomic.LoadInt64(&runs),
		"an action has no delete step and must not run during destroy")
	require.Equal(t, []string{"r"}, rec.order)
	requireEmptyState(t, store)
}

func TestDestroyClearsActionAndLibraryCallRecords(t *testing.T) {
	compositeBody := syntaxResourceComposite(t, "box",
		applyPlanFixture(t, "destroy-clears-action-and-library-call-records-1"))
	libs := testModules()
	compositeBody.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name:               "w",
		ResourceComposites: map[string]*CompositeType{"box": compositeBody},
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	// No leaf resources: only a root action, a library-call record, and
	// the composite's internal action. This is the shape that used to
	// plan as "No changes".
	src := applyPlanFixture(t, "destroy-clears-action-and-library-call-records-2")
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	_, err := planAndApply(exec)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, snap.Entries)

	destroyer := applyPlanTestExecutor(t, src, libs, store, stack)
	destroyer.Destroy = true
	plan, err := destroyer.Plan(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, plan.Steps,
		"destroy must plan to remove action and library-call records, not report no changes")
	for _, s := range plan.Steps {
		require.Equal(t, DecisionDestroy, s.Decision, s.Address)
	}

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	_, err = destroyer.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	requireEmptyState(t, store)
}

func TestDestroySkipsDeleteForAlreadyGoneResource(t *testing.T) {
	var c resourceCounters
	libs := resourceModules(&c)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	src := applyPlanFixture(t, "destroy-skips-delete-for-already-gone-resource")

	create := applyPlanTestExecutor(t, src, libs, store, stack)
	_, err := planAndApply(create)
	require.NoError(t, err)

	// The resource vanishes out of band; its read now reports it gone.
	c.readFn = func(any) (any, error) { return nil, ErrNotFound }

	destroyer := applyPlanTestExecutor(t, src, libs, store, stack)
	destroyer.Destroy = true
	plan, err := destroyer.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, DecisionDestroy, plan.Steps[0].Decision)
	require.True(t, plan.Steps[0].AlreadyGone, "a read that comes back gone marks the step")

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	atomic.StoreInt64(&c.reads, 0)
	_, err = destroyer.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, int64(0), atomic.LoadInt64(&c.reads),
		"an already-gone resource is dropped from state without a read")
	require.Equal(t, int64(0), atomic.LoadInt64(&c.deletes),
		"an already-gone resource is dropped from state without a delete")
	requireEmptyState(t, store)
}

func TestApplyPersistsDependsOn(t *testing.T) {
	src := applyPlanFixture(t, "apply-persists-depends-on")
	var c resourceCounters
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := resourceModules(&c)
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	_, err := planAndApply(exec)
	require.NoError(t, err)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	byAddr := map[string]*state.Entry{}
	for _, ent := range snap.Entries {
		byAddr[ent.Address] = ent
	}
	require.Contains(t, byAddr, "resource.base")
	require.Contains(t, byAddr, "resource.dependent")
	require.Equal(t, []string{"resource.base"},
		byAddr["resource.dependent"].DependsOn)
	require.Empty(t, byAddr["resource.base"].DependsOn)
}

func TestApplyPlanForEachResource(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-for-each-resource")
	var c resourceCounters
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := resourceModules(&c)
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	exec.Inputs = map[string]any{"configs": map[string]any{"alpha": int64(1), "beta": int64(2)}}
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	res, err := exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, int64(2), atomic.LoadInt64(&c.creates))
	require.Equal(t, "fake-alpha", res.Outputs["alpha-id"])
	require.Equal(t, "fake-beta", res.Outputs["beta-id"])

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addrs := map[string]bool{}
	for _, ent := range snap.Entries {
		addrs[ent.Address] = true
	}
	require.True(t, addrs["resource.many['alpha']"])
	require.True(t, addrs["resource.many['beta']"])
}

func TestApplyPlanForEachAction(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-for-each-action")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := testModules()
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	exec.Inputs = map[string]any{
		"names": map[string]any{"alpha": "hello-alpha", "beta": "hello-beta"},
	}
	res, err := planAndApply(exec)
	require.NoError(t, err)
	require.Equal(t, "hello-alpha", res.Outputs["alpha-said"])
	require.Equal(t, "hello-beta", res.Outputs["beta-said"])

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addrs := map[string]bool{}
	for _, ent := range snap.Entries {
		addrs[ent.Address] = true
	}
	require.True(t, addrs["action.many['alpha']"])
	require.True(t, addrs["action.many['beta']"])
}

func TestApplyPlanForEachActionSkipsUnchanged(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-for-each-action-skips-unchanged")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	var runs int64
	libs := countingModules(&runs)
	inputs := map[string]any{
		"names": map[string]any{"alpha": "first", "beta": "second"},
	}
	apply := func() {
		exec := applyPlanTestExecutor(t, src, libs, store, stack)
		exec.Inputs = inputs
		applyOnce(t, exec)
	}
	apply()
	require.Equal(t, int64(2), atomic.LoadInt64(&runs))
	apply()
	require.Equal(t, int64(2), atomic.LoadInt64(&runs),
		"second apply skips both instances because their trigger hashes match")
}

func TestApplyPlanForEachData(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-for-each-data")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := testModules()
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	exec.Inputs = map[string]any{
		"keys": map[string]any{"alpha": "alpha-key", "beta": "beta-key"},
	}
	res, err := planAndApply(exec)
	require.NoError(t, err)
	require.Equal(t, "looked-up:alpha-key", res.Outputs["alpha-value"])
	require.Equal(t, "looked-up:beta-key", res.Outputs["beta-value"])
}

func TestApplyPlanCreatesResource(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-creates-resource")
	var c resourceCounters
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := resourceModules(&c)

	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	res, err := exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, "fake-alpha", res.Outputs["id"])
	require.Equal(t, int64(1), c.creates)
}

func TestResourceCheckpointFailures(t *testing.T) {
	var got strings.Builder
	start := planFixture(t, "plan-create-for-fresh-resource")
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"create", start},
		{"update", planFixture(t, "plan-update-for-non-replace-field-change-2")},
		{"replace", planFixture(t, "plan-replace-for-replace-field-change-2")},
		{"destroy", refreshFixture(t, "empty")},
	} {
		var calls resourceCounters
		info := state.FactoryInfo{Name: "test-stack"}
		store := newStateStore(t)
		libs := resourceModules(&calls)
		if tc.name != "create" {
			applyOnce(t, planTestExecutor(t, start, libs, store, info))
			calls = resourceCounters{}
		}
		before, err := checkedCurrentRevision(t.Context(), store)
		require.NoError(t, err)
		failure := errors.New("cannot save snapshot")
		backend := &failingWriteBackend{Backend: store, failWrite: failure}
		_, applyErr := planAndApply(planTestExecutor(t, tc.src, libs, backend, info))
		require.ErrorIs(t, applyErr, failure)
		after, err := checkedCurrentRevision(t.Context(), store)
		require.NoError(t, err)
		require.Equal(t, before, after)
		fmt.Fprintln(&got, tc.name, calls.creates, calls.updates, calls.deletes, applyErr)
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/failed-checkpoints.txt"), got.String())
}

func TestApplyPlanPersistsCreateBeforeLaterFailure(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-persists-create-before-later-failure")
	store := newStateStore(t)
	var c incrementalResourceCounters

	err := applyIncrementalPlan(t, store, &c, src)
	require.ErrorIs(t, err, errIncrementalResource)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	first := snap.Find("resource.first")
	requireIncrementalOutputs(t, first, "first", 1)
	require.Nil(t, snap.Find("resource.later"))
}

func TestApplyPlanPersistsUpdateBeforeLaterFailure(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-persists-update-before-later-failure")
	store := newStateStore(t)
	seedIncrementalState(t, store,
		incrementalEntry("resource.first", "first", 1))
	var c incrementalResourceCounters

	err := applyIncrementalPlan(t, store, &c, src)
	require.ErrorIs(t, err, errIncrementalResource)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	first := snap.Find("resource.first")
	requireIncrementalOutputs(t, first, "first", 2)
	require.Equal(t, "first", first.Inputs["name"])
	require.EqualValues(t, 2, first.Inputs["size"])
	require.Nil(t, snap.Find("resource.later"))
}

func TestApplyPlanPersistsReplaceBeforeLaterFailure(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-persists-replace-before-later-failure")
	store := newStateStore(t)
	seedIncrementalState(t, store,
		incrementalEntry("resource.first", "old", 1))
	var c incrementalResourceCounters

	err := applyIncrementalPlan(t, store, &c, src)
	require.ErrorIs(t, err, errIncrementalResource)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	first := snap.Find("resource.first")
	requireIncrementalOutputs(t, first, "new", 1)
	require.Equal(t, "new", first.Inputs["name"])
	require.EqualValues(t, 1, first.Inputs["size"])
	require.Nil(t, snap.Find("resource.later"))
}

func TestApplyPlanPersistsDestroyBeforeLaterFailure(t *testing.T) {
	src := `description: 'empty'`
	store := newStateStore(t)
	seedIncrementalState(t, store,
		incrementalEntry("resource.orphan", "orphan", 1),
		incrementalEntry("resource.later", "fail-delete", 1))
	var c incrementalResourceCounters

	err := applyIncrementalPlan(t, store, &c, src)
	require.ErrorIs(t, err, errIncrementalResource)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, snap.Find("resource.orphan"))
	require.NotNil(t, snap.Find("resource.later"))
}

func TestReplacementImmediateNotFoundSkipsDelete(t *testing.T) {
	store := newStateStore(t)
	seedIncrementalState(t, store, incrementalEntry("resource.one", "old", 1))
	var counters incrementalResourceCounters
	libs := incrementalModules(&counters)
	exec := applyPlanTestExecutor(
		t,
		applyPlanFixture(t, "replacement-new"),
		libs,
		store,
		state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
	)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionReplace, findStep(t, plan, "resource.one").Decision)

	counters.readErr = ErrNotFound
	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	require.Equal(t, int64(0), atomic.LoadInt64(&counters.deletes))
	require.Equal(t, int64(1), atomic.LoadInt64(&counters.creates))
}

func TestReplacementDeleteFailurePreventsCreate(t *testing.T) {
	store := newStateStore(t)
	seedIncrementalState(t, store, incrementalEntry("resource.one", "fail-delete", 1))
	var counters incrementalResourceCounters
	err := applyIncrementalPlan(
		t,
		store,
		&counters,
		applyPlanFixture(t, "replacement-new"),
	)
	require.ErrorIs(t, err, errIncrementalResource)
	require.Equal(t, int64(0), atomic.LoadInt64(&counters.creates))
	requireIncrementalOutputs(t, currentEntry(t, store, "resource.one"), "fail-delete", 1)
}

func TestReplacementCreateFailurePersistsDeletion(t *testing.T) {
	store := newStateStore(t)
	seedIncrementalState(t, store, incrementalEntry("resource.one", "old", 1))
	var counters incrementalResourceCounters
	err := applyIncrementalPlan(
		t,
		store,
		&counters,
		applyPlanFixture(t, "replacement-create-fails"),
	)
	require.ErrorIs(t, err, errIncrementalResource)
	require.Equal(t, int64(1), atomic.LoadInt64(&counters.deletes))
	require.Nil(t, currentEntry(t, store, "resource.one"))
}

func TestCheckpointKeepsDependencyChanges(t *testing.T) {
	store := newStateStore(t)
	exec := &Executor{Store: store}
	rs := &runState{next: state.NewSnapshot(state.FactoryInfo{Name: "test-stack"}, store.Stack())}
	entry := incrementalEntry("resource.kept", "kept", 1)
	entry.DependsOn = []string{"resource.removed"}
	rs.upsertNext(entry)
	rev, err := exec.persistVersion(t.Context(), rs, rs.markNextDirty())
	require.NoError(t, err)
	require.True(t, rs.canReuseCheckpoint())

	rs.pruneNext([]PlanStep{{Kind: NodeResource, Address: entry.Address, Decision: DecisionNoOp}})
	final, err := exec.persist(t.Context(), rs)
	require.NoError(t, err)
	require.NotEqual(t, rev, final)
	var got strings.Builder
	for _, id := range []string{rev, final} {
		snap, err := store.Get(t.Context(), id)
		require.NoError(t, err)
		for _, item := range snap.Entries {
			fmt.Fprintln(&got, item.Address, item.DependsOn)
		}
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/checkpoint-entries.txt"), got.String())
}

func TestApplyCheckpointHistory(t *testing.T) {
	const dir = "testdata/ub/checkpoint-history"
	ubtest.Run(t, dir, func(_ string, src []byte) (string, []string) {
		store := newStateStore(t)
		info := state.FactoryInfo{Name: "test-stack"}
		exec := planTestExecutor(t, string(src), dataPlanModules(nil, nil), store, info)
		exec.Parallelism = 1
		var got strings.Builder
		first := 0
		for _, op := range []string{"apply", "destroy"} {
			exec.Destroy = op == "destroy"
			res, err := planAndApply(exec)
			require.NoError(t, err)
			current, err := store.CurrentRev(t.Context())
			require.NoError(t, err)
			require.Equal(t, current, res.WrittenRev)
			revs, err := store.List(t.Context())
			require.NoError(t, err)
			require.Equal(t, current, revs[len(revs)-1])
			for i, rev := range revs[first:] {
				snap, err := store.Get(t.Context(), rev)
				require.NoError(t, err)
				fmt.Fprintln(&got, op, i+1, snap.Outputs)
				for _, entry := range snap.Entries {
					fmt.Fprintln(&got, entry.Address, entry.Outputs)
				}
			}
			first = len(revs)
		}
		return got.String(), nil
	})
}

func TestApplyPlanSkipsIncrementalPersistForNoOpResources(t *testing.T) {
	store := newStateStore(t)
	var counters resourceCounters
	src := applyPlanFixture(t, "apply-persists-depends-on")
	libs := resourceModules(&counters)
	info := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	exec := applyPlanTestExecutor(t, src, libs, store, info)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)

	beforeRevs, err := store.List(t.Context())
	require.NoError(t, err)

	noopExec := applyPlanTestExecutor(t, src, libs, store, info)
	noopPlan, err := noopExec.Plan(context.Background())
	require.NoError(t, err)
	require.Equal(t, DecisionNoOp, findStep(t, noopPlan, "resource.base").Decision)
	require.Equal(t, DecisionNoOp, findStep(t, noopPlan, "resource.dependent").Decision)

	_, err = planAndApplyExisting(noopExec, noopPlan)
	require.NoError(t, err)

	afterRevs, err := store.List(t.Context())
	require.NoError(t, err)
	require.Equal(t, len(beforeRevs)+1, len(afterRevs))
	require.NotNil(t, currentEntry(t, store, "resource.base"))
	require.NotNil(t, currentEntry(t, store, "resource.dependent"))
}

func currentEntry(t *testing.T, store *local.Store, address string) *state.Entry {
	t.Helper()
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	return snap.Find(address)
}

func TestApplyPlanForEachComposite(t *testing.T) {
	composite := syntaxResourceComposite(t, "box",
		applyPlanFixture(t, "apply-plan-for-each-composite-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = libs
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": composite,
		},
	}
	src := applyPlanFixture(t, "apply-plan-for-each-composite-2")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	exec.Inputs = map[string]any{
		"configs": map[string]any{"alpha": int64(1), "beta": int64(2)},
	}
	res, err := planAndApply(exec)
	require.NoError(t, err)
	require.Equal(t, int64(2), atomic.LoadInt64(&c.creates),
		"each instance creates its own leaf")
	require.Equal(t, "fake-alpha", res.Outputs["alpha-id"])
	require.Equal(t, "fake-beta", res.Outputs["beta-id"])

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addrs := map[string]bool{}
	for _, ent := range snap.Entries {
		addrs[ent.Address] = ent.Composite
	}
	require.Equal(t, map[string]bool{
		"resource.many['alpha']":               true,
		"resource.many['beta']":                true,
		"resource.many['alpha']/resource.only": false,
		"resource.many['beta']/resource.only":  false,
	}, addrs)
}

func TestApplyPlanForEachCompositeOrphan(t *testing.T) {
	composite := syntaxResourceComposite(t, "box",
		applyPlanFixture(t, "apply-plan-for-each-composite-orphan-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = libs
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": composite,
		},
	}
	src := applyPlanFixture(t, "apply-plan-for-each-composite-orphan-2")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	apply := func(configs map[string]any) {
		exec := applyPlanTestExecutor(t, src, libs, store, stack)
		exec.Inputs = map[string]any{"configs": configs}
		applyOnce(t, exec)
	}
	apply(map[string]any{"alpha": true, "beta": true})
	require.Equal(t, int64(2), atomic.LoadInt64(&c.creates))
	apply(map[string]any{"alpha": true})
	require.Equal(t, int64(1), atomic.LoadInt64(&c.deletes),
		"the beta instance's internal leaf is destroyed when the key is removed")

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addrs := map[string]bool{}
	for _, ent := range snap.Entries {
		addrs[ent.Address] = true
	}
	require.True(t, addrs["resource.many['alpha']"])
	require.True(t, addrs["resource.many['alpha']/resource.only"])
	require.False(t, addrs["resource.many['beta']"])
	require.False(t, addrs["resource.many['beta']/resource.only"])
}

func TestApplyPlanCompositeUsesSyntaxBody(t *testing.T) {
	composite := parseSyntaxCompositeFixture(t,
		applyPlanFixture(t, "apply-plan-composite-uses-syntax-body-1"))
	body := composite.body
	var c resourceCounters
	libs := resourceModules(&c)
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": {Name: "box", SyntaxBody: &body, Libraries: libs},
		},
	}
	root := parseSyntaxFactoryFixture(t,
		applyPlanFixture(t, "apply-plan-composite-uses-syntax-body-2"))
	store := newStateStore(t)
	exec := &Executor{
		DAG:       BuildSyntaxDAG(root.body, libs),
		Libraries: libs,
		Store:     store,
		Factory:   state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
	}
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	res, err := exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, "fake-alpha-ok", res.Outputs["out"])
	require.Equal(t, int64(1), c.creates)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addresses := make([]string, len(snap.Entries))
	composites := make([]bool, len(snap.Entries))
	for i, e := range snap.Entries {
		addresses[i] = e.Address
		composites[i] = e.Composite
	}
	require.ElementsMatch(t, []string{"resource.x", "resource.x/resource.one"}, addresses)
	require.ElementsMatch(t, []bool{true, false}, composites)
}

func TestApplyPlanComposite(t *testing.T) {
	composite := syntaxResourceComposite(t, "box", applyPlanFixture(t, "apply-plan-composite-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": composite,
		},
	}
	src := applyPlanFixture(t, "apply-plan-composite-2")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	res, err := exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, "fake-alpha", res.Outputs["out"])
	require.Equal(t, int64(1), c.creates)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addresses := make([]string, len(snap.Entries))
	composites := make([]bool, len(snap.Entries))
	for i, e := range snap.Entries {
		addresses[i] = e.Address
		composites[i] = e.Composite
	}
	require.ElementsMatch(t,
		[]string{"resource.x", "resource.x/resource.one"},
		addresses)
	require.Contains(t, composites, true)
	require.Contains(t, composites, false)
}

func TestApplyPlanNestedComposite(t *testing.T) {
	clusterBody := syntaxResourceComposite(t, "cluster",
		applyPlanFixture(t, "apply-plan-nested-composite-1"))
	layerBody := syntaxResourceComposite(t, "layer",
		applyPlanFixture(t, "apply-plan-nested-composite-2"))
	var c resourceCounters
	libs := resourceModules(&c)
	libs["outer-lib"] = &Library{
		Name: "outer-lib",
		ResourceComposites: map[string]*CompositeType{
			"layer": layerBody,
		},
	}
	libs["inner-lib"] = &Library{
		Name: "inner-lib",
		ResourceComposites: map[string]*CompositeType{
			"cluster": clusterBody,
		},
	}
	clusterBody.Libraries = map[string]*Library{"core": libs["core"]}
	layerBody.Libraries = map[string]*Library{"inner-lib": libs["inner-lib"]}
	src := applyPlanFixture(t, "apply-plan-nested-composite-3")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	planExec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	// Apply runs without root inputs, mirroring the stack binary's
	// `apply` subcommand which only reads the plan file. Both
	// composite scopes (outer and inner) must be seeded from the plan
	// steps so the deepest leaf can read its `input.path`.
	applyExec := applyPlanTestExecutor(t, src, libs, store, stack)
	res, err := applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, "alpha", res.Outputs["out"])
	require.Equal(t, int64(1), c.creates)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addresses := []string{}
	for _, e := range snap.Entries {
		addresses = append(addresses, e.Address)
	}
	require.ElementsMatch(t,
		[]string{
			"resource.mine",
			"resource.mine/resource.only",
			"resource.mine/resource.only/resource.x",
		},
		addresses,
		"both boundaries persist as library-call records, plus the deepest leaf")
}

func TestApplyPlanCompositeOrphan(t *testing.T) {
	composite := syntaxResourceComposite(t, "box",
		applyPlanFixture(t, "apply-plan-composite-orphan-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": composite,
		},
	}
	first := applyPlanFixture(t, "apply-plan-composite-orphan-2")
	second := applyPlanFixture(t, "apply-plan-composite-orphan-3")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	planAndApply := func(src string) *Plan {
		exec := applyPlanTestExecutor(t, src, libs, store, stack)
		plan, err := exec.Plan(context.Background())
		require.NoError(t, err)
		encoded, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(encoded)
		require.NoError(t, err)
		_, err = exec.ApplyPlan(context.Background(), pf)
		require.NoError(t, err)
		return plan
	}

	planAndApply(first)
	require.Equal(t, int64(3), c.creates,
		"first apply creates two internals plus one root resource")
	require.Equal(t, int64(0), c.deletes)

	plan := planAndApply(second)
	require.Equal(t, int64(2), c.deletes,
		"both internals are destroyed when the call site goes away")

	destroyed := []string{}
	for _, step := range plan.Steps {
		if step.Decision == DecisionDestroy {
			destroyed = append(destroyed, step.Address)
		}
	}
	require.ElementsMatch(t,
		[]string{
			"resource.x/resource.one",
			"resource.x/resource.two",
		},
		destroyed,
		"the plan reports both internals as destroys")

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	addresses := []string{}
	for _, e := range snap.Entries {
		addresses = append(addresses, e.Address)
	}
	require.Equal(t, []string{"resource.keep"}, addresses,
		"only the root-level resource that stays in source remains in state")
}

func TestApplyPlanCompositeWithRootVarArgs(t *testing.T) {
	// The plan and apply phases run separately and apply does not
	// have access to the root inputs that plan used. The composite
	// boundary's args are evaluated at plan time and must seed the
	// composite scope at apply time so internals can read them.
	composite := syntaxResourceComposite(t, "hello",
		applyPlanFixture(t, "apply-plan-composite-with-root-input-args-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"hello": composite,
		},
	}
	src := applyPlanFixture(t, "apply-plan-composite-with-root-input-args-2")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	planExec := applyPlanTestExecutor(t, src, libs, store, stack)
	planExec.Inputs = map[string]any{"who": "world"}
	plan, err := planExec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	// Apply runs without root inputs, mirroring the stack binary's
	// `apply` subcommand which reads only the plan file.
	applyExec := applyPlanTestExecutor(t, src, libs, store, stack)
	_, err = applyExec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	require.Equal(t, int64(1), c.creates)

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	leaf := findEntryByAddr(snap, "resource.x/resource.greet")
	require.NotNil(t, leaf)
	require.Equal(t, "world", leaf.Inputs["name"])
}

func findEntryByAddr(snap *state.Snapshot, addr string) *state.Entry {
	for _, e := range snap.Entries {
		if e.Address == addr {
			return e
		}
	}
	return nil
}

func TestApplyPlanCompositeUpdateInPlace(t *testing.T) {
	composite := syntaxResourceComposite(t, "box",
		applyPlanFixture(t, "apply-plan-composite-update-in-place-1"))
	var c resourceCounters
	libs := resourceModules(&c)
	composite.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name: "w",
		ResourceComposites: map[string]*CompositeType{
			"box": composite,
		},
	}
	first := applyPlanFixture(t, "apply-plan-composite-update-in-place-2")
	second := applyPlanFixture(t, "apply-plan-composite-update-in-place-3")
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	planAndApply := func(src string) {
		exec := applyPlanTestExecutor(t, src, libs, store, stack)
		plan, err := exec.Plan(context.Background())
		require.NoError(t, err)
		encoded, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(encoded)
		require.NoError(t, err)
		_, err = exec.ApplyPlan(context.Background(), pf)
		require.NoError(t, err)
	}

	planAndApply(first)
	require.Equal(t, int64(1), c.creates)
	planAndApply(second)
	require.Equal(t, int64(1), c.creates,
		"unchanged composite call site does not recreate internals")
	require.Equal(t, int64(0), c.deletes)
	require.Equal(t, int64(0), c.updates)
}

func TestApplyPlanRefusesOnStateRevDrift(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-refuses-on-state-rev-drift")
	var c resourceCounters
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := resourceModules(&c)

	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	// Drift: a separate apply changes state out from under our plan.
	applyOnce(t, applyPlanTestExecutor(t, src, libs, store, stack))

	_, err = exec.ApplyPlan(context.Background(), pf)
	require.Error(t, err)
	require.Contains(t, err.Error(), "state-rev drift")
}

func TestApplyPlanWaitsForLock(t *testing.T) {
	src := applyPlanFixture(t, "apply-plan-waits-for-lock")
	var c resourceCounters
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	libs := resourceModules(&c)
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	held, err := store.Lock(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Unlock(t.Context()) })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = exec.ApplyPlan(ctx, pf)
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestApplyPlanRefusesOnStackMismatch(t *testing.T) {
	src := `description: 'x'`
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	exec := applyPlanTestExecutor(t, src, map[string]*Library{}, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)

	// Apply against a different stack identity.
	exec.Factory = state.FactoryInfo{Name: "different", Version: "v0", ContentRevision: "c0"}
	_, err = exec.ApplyPlan(context.Background(), pf)
	require.Error(t, err)
	require.Contains(t, err.Error(), "different")
}

func TestEncodeDecodePlan(t *testing.T) {
	plan := &Plan{
		Factory:  state.FactoryInfo{Name: "x", Version: "v1", ContentRevision: "abc"},
		Stack:    "prod",
		StateRev: "2026-05-01T00:00:00.000000000Z",
		StateMoves: []PlannedEntryMove{
			{From: "resource.old", To: "resource.x"},
		},
		Steps: []*PlanStep{
			{
				Address:  "resource.x",
				Kind:     NodeResource,
				Decision: DecisionCreate,
				Inputs:   map[string]any{"name": "x"},
			},
		},
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	require.Equal(t, plan.Factory.Name, pf.Factory.Name)
	require.Equal(t, plan.StateRev, pf.StateRev)
	require.Equal(t, plan.StateMoves, pf.StateMoves)
	require.Equal(t, "resource.x", pf.Steps[0].Address)
	require.Equal(t, DecisionCreate, pf.Steps[0].Decision)
}

func TestActionRerunsWhenTriggerSourceChanges(t *testing.T) {
	src := func(name string) string {
		return fmt.Sprintf(`%s: {
  one: core.thing { name: '%s', size: 1 }
}
%s: {
  observe: core.echo {
    @trigger: resource.one.id
    echo:     'observed'
  }
}
`, "resources", name, "actions")
	}

	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	var resCounters resourceCounters
	var actionRuns int64
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"thing": MakeResourceWith[countingResource, *countingResourceOutput, any](
					countingResourceDefinition(),
					func() *countingResource {
						return &countingResource{counters: &resCounters}
					},
				),
			},
			Actions: map[string]ActionRegistration{
				"echo": MakeActionWith[countingAction, any, any](
					func() *countingAction {
						return &countingAction{runs: &actionRuns}
					},
				),
			},
		},
	}

	planAndApply := func(stackSrc string) {
		exec := applyPlanTestExecutor(t, stackSrc, libs, store, stack)
		plan, err := exec.Plan(context.Background())
		require.NoError(t, err)
		encoded, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(encoded)
		require.NoError(t, err)
		_, err = exec.ApplyPlan(context.Background(), pf)
		require.NoError(t, err)
	}

	// First run: fresh state. Resource is created; action runs even though
	// its trigger references a not-yet-created resource.
	planAndApply(src("alpha"))
	require.Equal(t, int64(1), atomic.LoadInt64(&actionRuns))

	// Second run, same source: resource is unchanged, action should skip.
	planAndApply(src("alpha"))
	require.Equal(t, int64(1), atomic.LoadInt64(&actionRuns),
		"action should skip on the second run when upstream is unchanged")

	// Third run with the resource's replacement-selected name changed.
	// triggers a replace, which the action treats as a rerun signal.
	planAndApply(src("beta"))
	require.Equal(t, int64(2), atomic.LoadInt64(&actionRuns),
		"action should rerun when its upstream resource is changing")
}

func TestEncodePlanUsesNodeKindKey(t *testing.T) {
	plan := &Plan{
		Factory: state.FactoryInfo{Name: "x", Version: "v1", ContentRevision: "abc"},
		Steps: []*PlanStep{{
			Address:  "resource.x",
			Kind:     NodeResource,
			Decision: DecisionCreate,
		}},
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"node-kind": "resource"`)
	require.NotContains(t, string(encoded), `"kind": "resource"`)
}

func TestEncodePlanUsesDeferredConfig(t *testing.T) {
	plan := &Plan{
		Factory: state.FactoryInfo{Name: "x", Version: "v1", ContentRevision: "abc"},
		Steps: []*PlanStep{{
			Address:        "data-source.lookup",
			Kind:           NodeDataSource,
			Decision:       DecisionNoOp,
			DeferredConfig: "library-config.aws",
		}},
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)

	var got struct {
		Steps []map[string]any `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(encoded, &got))
	require.Equal(t, "library-config.aws", got.Steps[0]["deferred-config"])
}

func TestDecodePlanReadsDeferredConfig(t *testing.T) {
	b := []byte(`{
  "format-version": 2,
  "factory": {"name": "x", "version": "v1", "content-revision": "abc"},
  "steps": [{
    "address": "data-source.lookup",
    "node-kind": "data-source",
    "decision": "no-op",
    "deferred-config": "library-config.aws"
  }]
}`)
	pf, err := DecodePlan(b)
	require.NoError(t, err)
	require.Equal(t, "library-config.aws", pf.Steps[0].DeferredConfig)
}

func TestDecodePlanRejectsBadFormatVersion(t *testing.T) {
	bad := []byte(`{"format-version": 99, "factory": {"name": "x"}, "steps": []}`)
	_, err := DecodePlan(bad)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported format-version")
	require.Contains(t, err.Error(), "recreate the plan")
}

func TestActionRerunPersistsBeforeLaterStepFails(t *testing.T) {
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	var actionRuns int64
	var resCounters incrementalResourceCounters
	libs := map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"inc": MakeResourceWith[incrementalResource, *incrementalResourceOutput, any](
					incrementalResourceDefinition(),
					func() *incrementalResource {
						return &incrementalResource{counters: &resCounters}
					},
				),
			},
			Actions: map[string]ActionRegistration{
				"echo": MakeActionWith[countingAction, any, any](
					func() *countingAction {
						return &countingAction{runs: &actionRuns}
					},
				),
			},
		},
	}
	src := applyPlanFixture(t, "apply-plan-persists-action-before-later-failure")
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	_, err := planAndApply(exec)
	require.ErrorIs(t, err, errIncrementalResource)
	require.Equal(t, int64(1), atomic.LoadInt64(&actionRuns))

	ent := currentEntry(t, store, "action.first")
	require.NotNil(t, ent)
	require.NotEmpty(t, ent.TriggerHash)
	require.Equal(t, map[string]any{"echo": "ran"}, ent.Inputs)
	require.Equal(t, map[string]any{"echo": "ran"}, ent.Outputs)
}

func TestShortValuePreservesValidUTF8(t *testing.T) {
	got := shortValue(strings.Repeat("é", 80))
	require.True(t, utf8.ValidString(got), "shortValue split a UTF-8 rune: %q", got)
}
