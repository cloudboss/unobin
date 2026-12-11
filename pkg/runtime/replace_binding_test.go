package runtime

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type replaceOldOutput struct {
	ID string `ub:"id"`
}

type replaceOldResource struct {
	OldField string `ub:"old-field"`
	deletes  *atomic.Int64
	gotOld   *string
}

func (r *replaceOldResource) Create(_ context.Context, _ NoConfig) (*replaceOldOutput, error) {
	return &replaceOldOutput{ID: "old-" + r.OldField}, nil
}

func (r *replaceOldResource) Read(
	_ context.Context, _ NoConfig, prior Prior[replaceOldResource, *replaceOldOutput, NoConfig],
) (*replaceOldOutput, error) {
	return prior.Outputs, nil
}

func (r *replaceOldResource) Update(
	_ context.Context, _ NoConfig, _ Prior[replaceOldResource, *replaceOldOutput, NoConfig],
) (*replaceOldOutput, error) {
	return &replaceOldOutput{ID: "old-" + r.OldField}, nil
}

func (r *replaceOldResource) Delete(
	_ context.Context, _ NoConfig, _ Prior[replaceOldResource, *replaceOldOutput, NoConfig],
) error {
	r.deletes.Add(1)
	*r.gotOld = r.OldField
	return nil
}

type replaceNewOutput struct {
	ID string `ub:"id"`
}

type replaceNewResource struct {
	NewField string `ub:"new-field"`
	creates  *atomic.Int64
}

func (r *replaceNewResource) Create(_ context.Context, _ NoConfig) (*replaceNewOutput, error) {
	r.creates.Add(1)
	return &replaceNewOutput{ID: "new-" + r.NewField}, nil
}

func (r *replaceNewResource) Read(
	_ context.Context, _ NoConfig, prior Prior[replaceNewResource, *replaceNewOutput, NoConfig],
) (*replaceNewOutput, error) {
	return prior.Outputs, nil
}

func (r *replaceNewResource) Update(
	_ context.Context, _ NoConfig, _ Prior[replaceNewResource, *replaceNewOutput, NoConfig],
) (*replaceNewOutput, error) {
	return &replaceNewOutput{ID: "new-" + r.NewField}, nil
}

func (r *replaceNewResource) Delete(
	_ context.Context, _ NoConfig, _ Prior[replaceNewResource, *replaceNewOutput, NoConfig],
) error {
	return nil
}

func TestApplyReplaceAcrossBindingChangeWithDifferentSchemas(t *testing.T) {
	var oldDeletes, newCreates atomic.Int64
	var deletedOld string
	oldRes := MakeResourceWith(
		ResourceDefinition[replaceOldResource, *replaceOldOutput, NoConfig]{SchemaVersion: 1},
		func() *replaceOldResource {
			return &replaceOldResource{deletes: &oldDeletes, gotOld: &deletedOld}
		},
	)
	newRes := MakeResourceWith(
		ResourceDefinition[replaceNewResource, *replaceNewOutput, NoConfig]{SchemaVersion: 1},
		func() *replaceNewResource {
			return &replaceNewResource{creates: &newCreates}
		},
	)
	libs := map[string]*Library{
		"demo": LibraryWithPath(&Library{
			Resources: map[string]ResourceRegistration{
				"old-kind": oldRes,
				"new-kind": newRes,
			},
		}, "example.com/demo"),
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}

	src1 := `
  imports: { demo: 'example.com/demo' }
  resources: { item: demo.old-kind { old-field: 'alpha' } }
`
	exec1 := applyPlanTestExecutor(t, src1, libs, store, stack)
	_, err := planAndApply(exec1)
	require.NoError(t, err)

	src2 := `
  imports: { demo: 'example.com/demo' }
  resources: { item: demo.new-kind { new-field: 'beta' } }
`
	exec2 := applyPlanTestExecutor(t, src2, libs, store, stack)
	plan, err := exec2.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, DecisionReplace, plan.Steps[0].Decision)

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	_, err = exec2.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	assert.Equal(t, int64(1), oldDeletes.Load())
	assert.Equal(t, "alpha", deletedOld)
	assert.Equal(t, int64(1), newCreates.Load())
}
