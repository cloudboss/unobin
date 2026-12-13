package factorycli

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type deleteOrderResource struct {
	Name    string
	deletes *[]string
}

type deleteOrderOutput struct {
	ID string
}

type deleteOrderPrior = runtime.Prior[deleteOrderResource, *deleteOrderOutput, runtime.NoConfig]

func (r *deleteOrderResource) Create(
	context.Context, runtime.NoConfig,
) (*deleteOrderOutput, error) {
	return &deleteOrderOutput{ID: r.Name}, nil
}

func (*deleteOrderResource) Read(
	_ context.Context, _ runtime.NoConfig, p deleteOrderPrior,
) (*deleteOrderOutput, error) {
	return p.Outputs, nil
}

func (*deleteOrderResource) Update(
	_ context.Context, _ runtime.NoConfig, p deleteOrderPrior,
) (*deleteOrderOutput, error) {
	return p.Outputs, nil
}

func (r *deleteOrderResource) Delete(
	_ context.Context, _ runtime.NoConfig, p deleteOrderPrior,
) error {
	*r.deletes = append(*r.deletes, p.Inputs.Name)
	return nil
}

func TestStateRemovePreservesTransitiveDestroyOrder(t *testing.T) {
	store, _ := newStateMutationStore(t, "action.bridge")
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	snap.Find("action.bridge").DependsOn = []string{"resource.a"}
	for _, name := range []string{"a", "z"} {
		snap.Entries = append(snap.Entries, &state.Entry{
			Address:       "resource." + name,
			Category:      "resource",
			SchemaVersion: 1,
			Binding: &state.Binding{
				Alias:       "core",
				LibraryPath: "example.com/core",
				Export:      "unit",
			},
			Inputs:  map[string]any{"name": name},
			Outputs: map[string]any{"id": name},
		})
	}
	snap.Find("resource.z").DependsOn = []string{"action.bridge"}
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))

	_, err = removeStateMetadata(
		stateMetadata{Store: store, Stack: "dev"},
		mustStateOperationRef(t, "action.bridge"),
	)
	require.NoError(t, err)
	after, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, after.Find("action.bridge"))
	assert.Equal(t, []string{"resource.a"}, after.Find("resource.z").DependsOn)

	var deletes []string
	def := runtime.ResourceDefinition[deleteOrderResource, *deleteOrderOutput, runtime.NoConfig]{
		SchemaVersion: 1,
	}
	unit := runtime.MakeResourceWith[deleteOrderResource, *deleteOrderOutput, runtime.NoConfig](
		def, func() *deleteOrderResource { return &deleteOrderResource{deletes: &deletes} },
	)
	exec := &runtime.Executor{
		Parallelism: 1,
		Destroy:     true,
		DAG:         &runtime.DAG{},
		Store:       store,
		Factory:     after.Factory,
		Libraries: map[string]*runtime.Library{
			"core": {
				LibraryPath: "example.com/core",
				Resources:   map[string]runtime.ResourceRegistration{"unit": unit},
			},
		},
	}
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	body, err := runtime.EncodePlan(plan)
	require.NoError(t, err)
	saved, err := runtime.DecodePlan(body)
	require.NoError(t, err)
	_, err = exec.ApplyPlan(t.Context(), saved)
	require.NoError(t, err)
	assert.Equal(t, []string{"z", "a"}, deletes)
}

func TestRemoveSnapshotTargetCollapsesEdgesAndPrunesScopes(t *testing.T) {
	tests := []struct {
		name       string
		snap       *state.Snapshot
		target     string
		wantDeps   map[string][]string
		wantScopes []string
	}{
		{
			name: "removed intermediate resource",
			snap: &state.Snapshot{
				Entries: []*state.Entry{
					{Address: "resource.base", Category: "resource"},
					{
						Address:   "resource.mid",
						Category:  "resource",
						DependsOn: []string{"resource.base"},
					},
					{
						Address:   "resource.top",
						Category:  "resource",
						DependsOn: []string{"resource.mid"},
					},
					{Address: "resource.other", Category: "resource"},
				},
			},
			target: "resource.mid",
			wantDeps: map[string][]string{
				"resource.base":  nil,
				"resource.top":   {"resource.base"},
				"resource.other": nil,
			},
		},
		{
			name: "removed composite collapses through child edge",
			snap: &state.Snapshot{
				Scopes: []*state.Scope{{Address: "resource.box", Category: "resource"}},
				Entries: []*state.Entry{
					{Address: "resource.base", Category: "resource"},
					{Address: "resource.box", Category: "resource", Composite: true},
					{
						Address:   "resource.box/resource.inner",
						Category:  "resource",
						DependsOn: []string{"resource.base"},
					},
					{
						Address:   "resource.top",
						Category:  "resource",
						DependsOn: []string{"resource.box"},
					},
				},
			},
			target: "resource.box",
			wantDeps: map[string][]string{
				"resource.base": nil,
				"resource.top":  {"resource.base"},
			},
		},
		{
			name: "removed last leaf of scope-only composite prunes scope",
			snap: &state.Snapshot{
				Scopes: []*state.Scope{
					{Address: "resource.box", Category: "resource"},
					{Address: "resource.keep", Category: "resource"},
				},
				Entries: []*state.Entry{
					{Address: "resource.box/resource.leaf", Category: "resource"},
					{Address: "resource.keep/resource.leaf", Category: "resource"},
				},
			},
			target: "resource.box/resource.leaf",
			wantDeps: map[string][]string{
				"resource.keep/resource.leaf": nil,
			},
			wantScopes: []string{"resource.keep"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := removeSnapshotTarget(tt.snap, mustStateOperationRef(t, tt.target))
			require.NoError(t, err)

			gotDeps := make(map[string][]string, len(tt.snap.Entries))
			for _, ent := range tt.snap.Entries {
				gotDeps[ent.Address] = ent.DependsOn
			}
			assert.Equal(t, tt.wantDeps, gotDeps)

			var gotScopes []string
			for _, sc := range tt.snap.Scopes {
				gotScopes = append(gotScopes, sc.Address)
			}
			assert.Equal(t, tt.wantScopes, gotScopes)
		})
	}
}
