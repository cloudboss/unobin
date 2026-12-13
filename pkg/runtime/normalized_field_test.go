package runtime

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type normalizedOutput struct {
	ID   string
	Size int64
}

type normalizedPrior = Prior[normalizedResource, *normalizedOutput, NoConfig]

type normalizedResource struct {
	Name    string
	Size    int64
	minSize int64
}

func (r *normalizedResource) Create(context.Context, NoConfig) (*normalizedOutput, error) {
	return &normalizedOutput{ID: "id-" + r.Name, Size: max(r.minSize, r.Size)}, nil
}

func (*normalizedResource) Read(
	_ context.Context, _ NoConfig, p normalizedPrior,
) (*normalizedOutput, error) {
	return p.Outputs, nil
}

func (r *normalizedResource) Update(
	ctx context.Context, cfg NoConfig, _ normalizedPrior,
) (*normalizedOutput, error) {
	return r.Create(ctx, cfg)
}

func (*normalizedResource) Delete(context.Context, NoConfig, normalizedPrior) error {
	return nil
}

type normalizedAction struct {
	Name string
	Size int64
}

func (a *normalizedAction) Run(context.Context, NoConfig) (*normalizedOutput, error) {
	return &normalizedOutput{ID: "act-" + a.Name, Size: max(4, a.Size)}, nil
}

type normalizedData struct {
	Name string
	Size int64
}

func (d *normalizedData) Read(context.Context, NoConfig) (*normalizedOutput, error) {
	return &normalizedOutput{ID: "data-" + d.Name, Size: max(4, d.Size)}, nil
}

func normalizedTestLibs(minSize int64, replaceOnName bool) map[string]*Library {
	def := ResourceDefinition[normalizedResource, *normalizedOutput, NoConfig]{
		SchemaVersion: 1,
	}
	if replaceOnName {
		nameField := InputField(func(in *normalizedResource) *string { return &in.Name })
		def.Replace.Fields = []AnyInputField[normalizedResource]{nameField}
	}
	res := MakeResourceWith[normalizedResource, *normalizedOutput, NoConfig](
		def, func() *normalizedResource { return &normalizedResource{minSize: minSize} },
	)
	return map[string]*Library{
		"core": {
			Resources: map[string]ResourceRegistration{"thing": res},
			Actions: map[string]ActionRegistration{
				"act": MakeAction[normalizedAction, *normalizedOutput, NoConfig](),
			},
			DataSources: map[string]DataSourceRegistration{
				"lookup": MakeDataSource[normalizedData, *normalizedOutput, NoConfig](),
			},
		},
	}
}

func TestNormalizedOutputStaysPendingWhileInputOnlyResolves(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/normalized-output", "resource-chain")
	store := newStateStore(t)
	info := state.FactoryInfo{Name: "stack"}
	exec := planTestExecutor(t, src, normalizedTestLibs(4, false), store, info)

	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	b := findStep(t, plan, "resource.b")
	assert.Contains(t, b.UnresolvedInputs, "size")
	assert.NotContains(t, b.UnresolvedInputs, "name")
	assert.Equal(t, "a", b.Inputs["name"])

	_, err = planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(4), snap.Find("resource.b").Inputs["size"])

	// Update: provider now normalizes size to at least 8 when input changes.
	updatedSrc := ubtest.ReadValidFixture(t, "testdata/ub/normalized-output", "resource-chain")
	updatedSrc = strings.ReplaceAll(updatedSrc, "size: 1", "size: 2")
	updateExec := planTestExecutor(t, updatedSrc, normalizedTestLibs(8, false), store, info)
	updatePlan, err := updateExec.Plan(t.Context())
	require.NoError(t, err)
	assert.Contains(t, findStep(t, updatePlan, "resource.b").UnresolvedInputs, "size")
	_, err = planAndApplyExisting(updateExec, updatePlan)
	require.NoError(t, err)
	snap, err = store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(8), snap.Find("resource.b").Inputs["size"])

	// Replace: changing name forces replacement and normalizes size to 16.
	replaceSrc := strings.ReplaceAll(updatedSrc, "name: 'a'", "name: 'a2'")
	replaceExec := planTestExecutor(t, replaceSrc, normalizedTestLibs(16, true), store, info)
	replacePlan, err := replaceExec.Plan(t.Context())
	require.NoError(t, err)
	assert.Equal(t, DecisionReplace, findStep(t, replacePlan, "resource.a").Decision)
	assert.Contains(t, findStep(t, replacePlan, "resource.b").UnresolvedInputs, "size")
	_, err = planAndApplyExisting(replaceExec, replacePlan)
	require.NoError(t, err)
	snap, err = store.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(16), snap.Find("resource.b").Inputs["size"])
}

func TestNormalizedOutputForDeferredDataActionAndComposite(t *testing.T) {
	t.Run("deferred data source", func(t *testing.T) {
		src := ubtest.ReadValidFixture(t, "testdata/ub/normalized-output", "deferred-data")
		store := newStateStore(t)
		exec := planTestExecutor(
			t, src, normalizedTestLibs(4, false), store, state.FactoryInfo{Name: "stack"},
		)
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		assert.Contains(t, findStep(t, plan, "resource.b").UnresolvedInputs, "size")
		_, err = planAndApplyExisting(exec, plan)
		require.NoError(t, err)
		snap, err := store.Current(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(4), snap.Find("resource.b").Inputs["size"])
	})

	t.Run("action overlapping output", func(t *testing.T) {
		src := ubtest.ReadValidFixture(t, "testdata/ub/normalized-output", "action-overlap")
		store := newStateStore(t)
		exec := planTestExecutor(
			t, src, normalizedTestLibs(4, false), store, state.FactoryInfo{Name: "stack"},
		)
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		assert.Contains(t, findStep(t, plan, "resource.b").UnresolvedInputs, "size")
		res, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)
		assert.Equal(t, int64(4), res.Outputs["act-size"])
		snap, err := store.Current(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(4), snap.Find("resource.b").Inputs["size"])
	})

	t.Run("composite consumer", func(t *testing.T) {
		libs := normalizedTestLibs(4, false)
		compBody := ubtest.ReadValidFixture(
			t, "testdata/ub/normalized-output", "composite-consumer",
		)
		comp := syntaxResourceComposite(t, "use", compBody)
		comp.Libraries = libs
		wrap := &Library{}
		wrap.AddComposite(comp)
		libs["wrap"] = wrap

		src := ubtest.ReadValidFixture(t, "testdata/ub/normalized-output", "composite-factory")
		store := newStateStore(t)
		exec := planTestExecutor(t, src, libs, store, state.FactoryInfo{Name: "stack"})
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		assert.Contains(t, findStep(t, plan, "resource.c").UnresolvedInputs, "size")
		res, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)
		assert.Equal(t, int64(4), res.Outputs["size"])
	})
}

func TestOutputFieldNamesHandlesTagsAndSquash(t *testing.T) {
	type embedded struct {
		InnerSize int64  `ub:"inner-size"`
		Skipped   string `ub:"-"`
	}
	type tagged struct {
		embedded `ub:",squash"`
		Named    string `ub:"custom-name"`
		Plain    int64
		Ignored  string `ub:"-"`
		private  string
	}
	_ = tagged{private: "x"}

	got := outputFieldNames(reflect.TypeFor[*tagged]())
	assert.Equal(t, map[string]bool{
		"inner-size":  true,
		"custom-name": true,
		"plain":       true,
	}, got)
	assert.Nil(t, outputFieldNames(nil))
	assert.Nil(t, outputFieldNames(reflect.TypeFor[any]()))
	assert.Nil(t, outputFieldNames(reflect.TypeFor[map[string]any]()))
}
