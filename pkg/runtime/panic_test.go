package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// panicResource panics in every CRUD method so the boundary guard can
// be exercised one operation at a time.
type panicResource struct {
	Name string
}

type panicResourceOutput struct{}

func (r *panicResource) Create(context.Context, any) (*panicResourceOutput, error) {
	panic("boom in create")
}

func (r *panicResource) Read(
	context.Context, any, Prior[panicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	panic("boom in read")
}

func (r *panicResource) Update(
	context.Context, any, Prior[panicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	panic("boom in update")
}

func (r *panicResource) Delete(
	context.Context, any, Prior[panicResource, *panicResourceOutput, any],
) error {
	panic("boom in delete")
}

// createPanicResource panics only in Create and reports absence from
// Read, so a plan for a fresh resource reaches apply without tripping
// the guard during the plan-time read.
type createPanicResource struct {
	Name string
}

func (r *createPanicResource) Create(context.Context, any) (*panicResourceOutput, error) {
	panic("boom in create")
}

func (r *createPanicResource) Read(
	context.Context, any, Prior[createPanicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	return nil, ErrNotFound
}

func (r *createPanicResource) Update(
	context.Context, any, Prior[createPanicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	return nil, nil
}

func (r *createPanicResource) Delete(
	context.Context, any, Prior[createPanicResource, *panicResourceOutput, any],
) error {
	return nil
}

// migratePanicResource reports a newer schema version than its recorded
// state and panics during migration, so the plan/refresh upgrade path
// can be exercised.
type migratePanicResource struct {
	Name string
}

func (r *migratePanicResource) Create(
	context.Context,
	any,
) (*panicResourceOutput, error) {
	return &panicResourceOutput{}, nil
}
func (r *migratePanicResource) Read(
	context.Context, any, Prior[migratePanicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	return &panicResourceOutput{}, nil
}

func (r *migratePanicResource) Update(
	context.Context, any, Prior[migratePanicResource, *panicResourceOutput, any],
) (*panicResourceOutput, error) {
	return &panicResourceOutput{}, nil
}

func (r *migratePanicResource) Delete(
	context.Context, any, Prior[migratePanicResource, *panicResourceOutput, any],
) error {
	return nil
}

func migratePanic(int, MigrationState) (MigrationState, error) {
	panic("boom in migrate")
}

type panicAction struct{}

func (a *panicAction) Run(context.Context, any) (any, error) {
	panic("boom in run")
}

type panicData struct{}

func (d *panicData) Read(context.Context, any) (any, error) {
	panic("boom in data read")
}

func requirePanicError(t *testing.T, err error, wantValue string) *PanicError {
	t.Helper()
	require.Error(t, err)
	pe, ok := errors.AsType[*PanicError](err)
	require.True(t, ok, "want *PanicError, got %T", err)
	require.Contains(t, pe.Error(), wantValue)
	require.NotEmpty(t, pe.Stack, "a recovered panic should keep its stack")
	return pe
}

func TestPanicErrorMessage(t *testing.T) {
	named := &PanicError{Op: "creating this resource", Library: "boom", Value: "kaboom"}
	require.Equal(t,
		"panic in the boom library while creating this resource: kaboom", named.Error())
	unplaced := &PanicError{Op: "creating this resource", Value: "kaboom"}
	require.Equal(t,
		"panic in the library while creating this resource: kaboom", unplaced.Error())
	core := &PanicError{Op: "calling @core.length", Value: "kaboom", Core: true}
	require.Equal(t, "panic in unobin while calling @core.length: kaboom", core.Error())
}

func TestResourceCreatePanicBecomesError(t *testing.T) {
	reg := MakeResource[panicResource, *panicResourceOutput, any](
		testResourceDefinition[panicResource, *panicResourceOutput, any](),
	)
	_, err := reg.Create(context.Background(), reg.NewReceiver(), nil)
	pe := requirePanicError(t, err, "boom in create")
	require.False(t, pe.Core)
}

func TestResourceReadPanicBecomesError(t *testing.T) {
	reg := MakeResource[panicResource, *panicResourceOutput, any](
		testResourceDefinition[panicResource, *panicResourceOutput, any](),
	)
	_, err := reg.Read(context.Background(), reg.NewReceiver(), nil, resourcePrior{})
	_ = requirePanicError(t, err, "boom in read")
}

func TestResourceUpdatePanicBecomesError(t *testing.T) {
	reg := MakeResource[panicResource, *panicResourceOutput, any](
		testResourceDefinition[panicResource, *panicResourceOutput, any](),
	)
	_, err := reg.Update(context.Background(), reg.NewReceiver(), nil, resourcePrior{})
	_ = requirePanicError(t, err, "boom in update")
}

func TestResourceDeletePanicBecomesError(t *testing.T) {
	reg := MakeResource[panicResource, *panicResourceOutput, any](
		testResourceDefinition[panicResource, *panicResourceOutput, any](),
	)
	err := reg.Delete(context.Background(), reg.NewReceiver(), nil, resourcePrior{})
	_ = requirePanicError(t, err, "boom in delete")
}

func TestActionRunPanicBecomesError(t *testing.T) {
	reg := MakeAction[panicAction, any, any]()
	_, err := reg.Run(context.Background(), reg.NewReceiver(), nil)
	_ = requirePanicError(t, err, "boom in run")
}

func TestDataSourceReadPanicBecomesError(t *testing.T) {
	reg := MakeDataSource[panicData, any, any]()
	_, err := reg.Read(context.Background(), reg.NewReceiver(), nil)
	_ = requirePanicError(t, err, "boom in data read")
}

func TestLibraryFunctionPanicBecomesError(t *testing.T) {
	ctx := &EvalContext{Libraries: map[string]*Library{
		"boom": {
			Name: "boom",
			Functions: map[string]FunctionType{
				"explode": {Name: "explode", Func: func([]any) (any, error) { panic("boom in fn") }},
			},
		},
	}}
	_, err := Eval(parseValue(t, "boom.explode()"), ctx)
	pe := requirePanicError(t, err, "boom in fn")
	require.False(t, pe.Core, "a library function panic is attributed to the library")
	require.Equal(t, "boom", pe.Library, "the function names its own library")
}

func TestCoreFunctionPanicBecomesError(t *testing.T) {
	coreFunctions["test-panic"] = FunctionType{
		Name: "test-panic",
		Func: func([]any) (any, error) { panic("boom in core") },
	}
	defer delete(coreFunctions, "test-panic")
	_, err := evalCore(t, "@core.test-panic()", nil)
	pe := requirePanicError(t, err, "boom in core")
	require.True(t, pe.Core, "a @core panic is attributed to unobin")
}

func TestBlameLibrary(t *testing.T) {
	// Not a PanicError: no-op, must not panic.
	blameLibrary(errors.New("plain"), "boom")

	// Unplaced library panic takes the alias.
	fresh := &PanicError{Op: "reading this resource"}
	blameLibrary(fresh, "boom")
	require.Equal(t, "boom", fresh.Library)

	// Already attributed: not overwritten.
	already := &PanicError{Op: "x", Library: "boom"}
	blameLibrary(already, "other")
	require.Equal(t, "boom", already.Library)

	// A unobin (@core) panic is never blamed on a library.
	core := &PanicError{Op: "x", Core: true}
	blameLibrary(core, "boom")
	require.Empty(t, core.Library)
}

// TestReadObservedPanicNamesLibrary covers the plan, refresh, reconcile,
// and destroy read paths at once: they all funnel resource reads through
// readObserved, which names the failing library from the alias in hand.
func TestReadObservedPanicNamesLibrary(t *testing.T) {
	reg := MakeResource[panicResource, *panicResourceOutput, any](
		testResourceDefinition[panicResource, *panicResourceOutput, any](),
	)
	_, err := (&Executor{}).readObserved(context.Background(), reg, "boom", nil, resourcePrior{})
	pe := requirePanicError(t, err, "boom in read")
	require.Equal(t, "boom", pe.Library)
}

func TestMigrateEntryPanicNamesLibrary(t *testing.T) {
	reg := MakeResource[migratePanicResource, *panicResourceOutput, any](
		ResourceDefinition[migratePanicResource, *panicResourceOutput, any]{
			SchemaVersion: 2,
			Migrate:       migratePanic,
		},
	)
	_, err := migrateEntry(reg, "boom", 1, MigrationState{})
	pe := requirePanicError(t, err, "boom in migrate")
	require.Equal(t, "boom", pe.Library)
}

// TestApplyResourcePanicBecomesApplyError is the end-to-end case: a
// library that panics in Create no longer crashes the process. The
// panic is recovered at the boundary, flows back through the scheduler
// as an ApplyError, and unwraps to the PanicError, so the lock releases
// and the operator gets a re-plannable failure.
func TestApplyResourcePanicBecomesApplyError(t *testing.T) {
	libs := map[string]*Library{
		"boom": {
			Name: "boom",
			Resources: map[string]ResourceRegistration{
				"it": MakeResource[createPanicResource, *panicResourceOutput, any](
					testResourceDefinition[createPanicResource, *panicResourceOutput, any](),
				),
			},
		},
	}
	dag, syntaxSource := syntaxDAGAndBody(t,
		ubtest.ReadValidFixture(t, "testdata/ub/panic", "resource"), libs)
	exec := &Executor{
		DAG:          dag,
		SyntaxSource: syntaxSource,
		Libraries:    libs,
		Store:        newStateStore(t),
		Factory:      state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"},
		Parallelism:  1,
	}
	_, err := planAndApply(exec)
	require.Error(t, err)

	ae, ok := errors.AsType[*ApplyError](err)
	require.True(t, ok, "want *ApplyError, got %T", err)
	assert.Equal(t, "resource.x", ae.Address)

	pe, ok := errors.AsType[*PanicError](err)
	require.True(t, ok, "ApplyError should unwrap to *PanicError")
	assert.Equal(t, "boom", pe.Library, "the scheduler names the failing node's library")
	assert.Contains(t, pe.Error(), "boom in create")
	assert.Contains(t, pe.Error(),
		"panic in the boom library while creating this resource")
}

func TestReconcileCompositeOutputsReturnsPanicError(t *testing.T) {
	e := &Executor{
		DAG: &DAG{
			Nodes: map[string]*Node{
				"resource.comp": {
					Address:             "resource.comp",
					Kind:                NodeResource,
					CompositeSyntaxBody: &syntax.FactoryBody{},
				},
			},
		},
	}
	rs := &runState{
		composites: map[string]*EvalContext{"resource.comp": {}},
	}
	pf := &PlanFile{
		Steps: []PlanStep{
			{Address: "resource.comp", Kind: NodeResource, Composite: true, Decision: DecisionEval},
		},
	}
	err := e.reconcileCompositeOutputs(rs, pf, map[string]bool{"resource.comp": true})
	pe, ok := errors.AsType[*PanicError](err)
	require.True(t, ok, "want *PanicError, got %v", err)
	assert.True(t, pe.Core)
	assert.NotEmpty(t, pe.Stack)
}

func TestRethrowCorePanics(t *testing.T) {
	prev := rethrowCorePanics.Swap(true)
	t.Cleanup(func() { rethrowCorePanics.Store(prev) })

	require.PanicsWithValue(t, "internal boom", func() {
		_, _ = guard("testing", true, func() (int, error) {
			panic("internal boom")
		})
	})

	_, err := guard("testing", false, func() (int, error) {
		panic("library boom")
	})
	pe := requirePanicError(t, err, "library boom")
	assert.False(t, pe.Core)
}
