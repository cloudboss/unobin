package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type migV2Output struct {
	ID string `ub:"id"`
}

type migV2Resource struct {
	NewName string `ub:"new-name"`
	deleted *string
}

func (r *migV2Resource) Create(_ context.Context, _ NoConfig) (*migV2Output, error) {
	return &migV2Output{ID: r.NewName}, nil
}

func (r *migV2Resource) Read(
	_ context.Context, _ NoConfig, _ Prior[migV2Resource, *migV2Output, NoConfig],
) (*migV2Output, error) {
	return &migV2Output{ID: r.NewName}, nil
}

func (r *migV2Resource) Update(
	_ context.Context, _ NoConfig, _ Prior[migV2Resource, *migV2Output, NoConfig],
) (*migV2Output, error) {
	return &migV2Output{ID: r.NewName}, nil
}

func (r *migV2Resource) Delete(
	_ context.Context, _ NoConfig, _ Prior[migV2Resource, *migV2Output, NoConfig],
) error {
	*r.deleted = r.NewName
	return nil
}

func TestDestroyMigratesOldSchemaVersion(t *testing.T) {
	var deletedName string
	res := MakeResourceWith(
		ResourceDefinition[migV2Resource, *migV2Output, NoConfig]{
			SchemaVersion: 2,
			Migrate: func(from int, st MigrationState) (MigrationState, error) {
				if from == 1 {
					return MigrationState{
						Inputs:  map[string]any{"new-name": st.Inputs["old-name"]},
						Outputs: st.Outputs,
					}, nil
				}
				return st, nil
			},
		},
		func() *migV2Resource { return &migV2Resource{deleted: &deletedName} },
	)
	libs := map[string]*Library{
		"demo": LibraryWithPath(&Library{
			Resources: map[string]ResourceRegistration{"thing": res},
		}, "example.com/demo"),
	}
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	snap := &state.Snapshot{
		FormatVersion: state.CurrentFormatVersion,
		Factory:       stack,
		Stack:         store.Stack(),
		Entries: []*state.Entry{{
			Address:       "resource.thing",
			Category:      string(NodeResource),
			Binding:       &state.Binding{Alias: "demo", LibraryPath: "example.com/demo", Export: "thing"},
			SchemaVersion: 1,
			Inputs:        map[string]any{"old-name": "legacy-val"},
			Outputs:       map[string]any{"id": "legacy-val"},
		}},
	}
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))

	src := applyPlanFixture(t, "destroy-migrates-old-schema")
	exec := applyPlanTestExecutor(t, src, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.Steps, 1)
	require.Equal(t, DecisionDestroy, plan.Steps[0].Decision)

	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(encoded)
	require.NoError(t, err)
	_, err = exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
	assert.Equal(t, "legacy-val", deletedName)
	requireEmptyState(t, store)
}
