package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestLibraryIdentityRejectsReboundAliasAtRoot(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T, exec *Executor, other *resourceCounters) error
	}{
		{
			name: "replace",
			run: func(_ *testing.T, exec *Executor, _ *resourceCounters) error {
				_, err := planAndApply(exec)
				return err
			},
		},
		{
			name: "orphan removal",
			run: func(t *testing.T, exec *Executor, _ *resourceCounters) error {
				empty := planTestExecutor(
					t,
					applyPlanFixture(t, "destroy-migrates-old-schema"),
					exec.Libraries,
					exec.Store,
					exec.Factory,
				)
				_, err := planAndApply(empty)
				return err
			},
		},
		{
			name: "destroy",
			run: func(_ *testing.T, exec *Executor, _ *resourceCounters) error {
				exec.Destroy = true
				_, err := planAndApply(exec)
				return err
			},
		},
		{
			name: "refresh",
			run: func(t *testing.T, exec *Executor, other *resourceCounters) error {
				other.readFn = func(any) (any, error) { return nil, ErrNotFound }
				_, err := exec.Refresh(t.Context())
				return err
			},
		},
	}

	source := planFixture(t, "plan-update-reverts-drift")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var original, other resourceCounters
			store := newStateStore(t)
			makeExec := func(c *resourceCounters, path string) *Executor {
				libs := resourceModules(c)
				libs["core"].LibraryPath = path
				return planTestExecutor(
					t, source, libs, store,
					state.FactoryInfo{Name: "stack", ContentRevision: path},
				)
			}
			applyOnce(t, makeExec(&original, "example.org/first"))
			before, err := store.Current(t.Context())
			require.NoError(t, err)
			require.Equal(t, "example.org/first", before.Find("resource.one").Binding.LibraryPath)

			err = tt.run(t, makeExec(&other, "example.org/second"), &other)
			require.Error(t, err)
			assert.Zero(t, other.reads)
			assert.Zero(t, other.deletes)
			assert.Zero(t, other.creates)
			after, err := store.Current(t.Context())
			require.NoError(t, err)
			assert.Equal(t, before.Entries, after.Entries)
		})
	}
}

func TestLibraryIdentityRejectsReboundAliasInComposite(t *testing.T) {
	tests := []struct {
		name      string
		rebind    string
		operation string
	}{
		{name: "inner alias on replace", rebind: "inner", operation: "replace"},
		{name: "inner alias on orphan", rebind: "inner", operation: "orphan"},
		{name: "inner alias on destroy", rebind: "inner", operation: "destroy"},
		{name: "inner alias on refresh", rebind: "inner", operation: "refresh"},
		{name: "outer alias on replace", rebind: "outer", operation: "replace"},
		{name: "outer alias on orphan", rebind: "outer", operation: "orphan"},
		{name: "outer alias on destroy", rebind: "outer", operation: "destroy"},
		{name: "outer alias on refresh", rebind: "outer", operation: "refresh"},
	}

	makeCompositeLibs := func(
		t *testing.T,
		wrapperPath, fixPath string,
		reads, deletes *[]string,
	) map[string]*Library {
		t.Helper()
		library := configurationScopeLibrary(t, NodeResource, false)
		library.LibraryPath = wrapperPath
		fix := configuredPrimitive(library)
		fix.LibraryPath = fixPath
		fix.Resources = configuredLibrariesRecording(reads, deletes)["fix"].Resources
		return map[string]*Library{"wrapper": library}
	}

	source := configurationScopeFixture(t, "state-factory.ub")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var origReads, origDeletes []string
			origLibs := makeCompositeLibs(
				t, "example.org/wrapper-a", "example.org/fix-a", &origReads, &origDeletes,
			)
			first := scopedConfigurationExecutor(t, source, origLibs)
			first.Inputs = map[string]any{"endpoint": "ROOT"}
			applyOnce(t, first)
			before, err := first.Store.Current(t.Context())
			require.NoError(t, err)

			nextWrapperPath := "example.org/wrapper-a"
			nextFixPath := "example.org/fix-a"
			if tt.rebind == "outer" {
				nextWrapperPath = "example.org/wrapper-b"
			} else {
				nextFixPath = "example.org/fix-b"
			}
			var otherReads, otherDeletes []string
			nextLibs := makeCompositeLibs(
				t, nextWrapperPath, nextFixPath, &otherReads, &otherDeletes,
			)
			nextSource := source
			if tt.operation == "orphan" {
				nextSource = applyPlanFixture(t, "destroy-migrates-old-schema")
			}
			next := configurationTestExecutor(t, nextSource, nextLibs)
			next.Store = first.Store
			next.Factory = state.FactoryInfo{Name: first.Factory.Name, ContentRevision: "next"}
			next.Inputs = map[string]any{"endpoint": "ROOT"}
			next.Parallelism = 1

			switch tt.operation {
			case "refresh":
				_, err = next.Refresh(t.Context())
			case "destroy":
				next.Destroy = true
				_, err = planAndApply(next)
			default:
				_, err = planAndApply(next)
			}
			require.Error(t, err)
			assert.Empty(t, otherReads)
			assert.Empty(t, otherDeletes)
			after, err := first.Store.Current(t.Context())
			require.NoError(t, err)
			assert.Equal(t, before.Entries, after.Entries)
		})
	}
}

func TestLibraryIdentityApplyDestroyChecksPathBeforeAlreadyGone(t *testing.T) {
	var original, other resourceCounters
	store := newStateStore(t)
	source := planFixture(t, "plan-update-reverts-drift")
	makeExec := func(c *resourceCounters, path string) *Executor {
		libs := resourceModules(c)
		libs["core"].LibraryPath = path
		return planTestExecutor(
			t, source, libs, store,
			state.FactoryInfo{Name: "stack", ContentRevision: "rev-1"},
		)
	}
	applyOnce(t, makeExec(&original, "example.org/first"))
	before, err := store.Current(t.Context())
	require.NoError(t, err)
	rev, err := store.CurrentRev(t.Context())
	require.NoError(t, err)

	pf := &PlanFile{
		FormatVersion: PlanFormatVersion,
		Factory:       FactoryRef{Name: "stack", ContentRevision: "rev-1"},
		Stack:         store.Stack(),
		StateRev:      rev,
		Destroy:       true,
		Steps: []PlanStep{{
			Address:      "resource.one",
			Kind:         NodeResource,
			Decision:     DecisionDestroy,
			AlreadyGone:  true,
			Binding:      before.Find("resource.one").Binding,
			Inputs:       before.Find("resource.one").Inputs,
			PriorInputs:  before.Find("resource.one").Inputs,
			PriorOutputs: before.Find("resource.one").Outputs,
		}},
	}
	next := makeExec(&other, "example.org/second")
	next.Destroy = true
	_, err = next.ApplyPlan(context.Background(), pf)
	require.Error(t, err)
	assert.Zero(t, other.reads)
	assert.Zero(t, other.deletes)
	after, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before.Entries, after.Entries)
}

func TestLibraryIdentityRefreshChecksBindingBeforePriorConfig(t *testing.T) {
	var original, other resourceCounters
	store := newStateStore(t)
	source := planFixture(t, "plan-update-reverts-drift")
	firstLibs := resourceModules(&original)
	firstLibs["core"].LibraryPath = "example.org/first"
	applyOnce(t, planTestExecutor(
		t, source, firstLibs, store,
		state.FactoryInfo{Name: "stack", ContentRevision: "first"},
	))
	before, err := store.Current(t.Context())
	require.NoError(t, err)

	var configReads int
	nextLibs := resourceModules(&other)
	nextLibs["core"].LibraryPath = "example.org/second"
	nextLibs["core"].Configuration = configuredLibraries()["fix"].Configuration
	nextLibs["auth"] = &Library{
		LibraryPath: "example.org/auth",
		DataSources: map[string]DataSourceRegistration{
			"cfg": MakeDataSourceWith[countingConfigData, any, any](func() *countingConfigData {
				return &countingConfigData{reads: &configReads}
			}),
		},
	}
	nextSrc := ubtest.ReadValidFixture(
		t, "testdata/ub/library-identity", "refresh-prior-config",
	)
	next := planTestExecutor(
		t, nextSrc, nextLibs, store,
		state.FactoryInfo{Name: "stack", ContentRevision: "second"},
	)
	next.DAG.Nodes["data-source.cfg"].Nonpersistent = true
	_, err = next.Refresh(t.Context())
	require.ErrorContains(t, err, "example.org/first")
	assert.Zero(t, configReads)
	assert.Zero(t, other.reads)
	after, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before.Entries, after.Entries)
}

type countingConfigData struct {
	reads *int
}

func (d *countingConfigData) Read(_ context.Context, _ any) (any, error) {
	*d.reads++
	return map[string]any{"endpoint": "wrong"}, nil
}
