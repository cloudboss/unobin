package runtime

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func scopeDefaultsFixture(t *testing.T, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/scope-defaults", name)
}

func TestStateScopeRestoresOmittedDefaultsAcrossOperations(t *testing.T) {
	tests := []struct {
		name      string
		nested    bool
		forEach   bool
		operation string
	}{
		{name: "single/refresh", operation: "refresh"},
		{name: "single/destroy", operation: "destroy"},
		{name: "single/orphan", operation: "orphan"},
		{name: "nested/refresh", nested: true, operation: "refresh"},
		{name: "nested/destroy", nested: true, operation: "destroy"},
		{name: "for-each/refresh", forEach: true, operation: "refresh"},
		{name: "for-each/destroy", forEach: true, operation: "destroy"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reads, deletes []string
			innerBody := scopeDefaultsFixture(t, "composite-default")
			innerComp := syntaxResourceComposite(t, "app", innerBody)
			innerComp.Libraries = configuredLibrariesRecording(&reads, &deletes)
			wrapper := &Library{}
			wrapper.AddComposite(innerComp)
			if tt.nested {
				outerComp := syntaxResourceComposite(
					t, "app", scopeDefaultsFixture(t, "outer-default"),
				)
				outerComp.Libraries = map[string]*Library{"inner": wrapper}
				outerLib := &Library{}
				outerLib.AddComposite(outerComp)
				wrapper = outerLib
			}
			libs := map[string]*Library{"wrapper": wrapper}
			factory := scopeDefaultsFixture(t, "factory-omitted")
			if tt.forEach {
				factory = scopeDefaultsFixture(t, "factory-foreach")
			}

			exec := scopedConfigurationExecutor(t, factory, libs)
			first := applyOnce(t, exec)
			require.Equal(t, "region-a", first.Outputs["endpoint"])
			reads = nil
			deletes = nil

			nextFactory := factory
			if tt.operation == "orphan" {
				nextFactory = scopeDefaultsFixture(t, "factory-empty")
			}
			next := configurationTestExecutor(t, nextFactory, libs)
			next.Store = exec.Store
			next.Factory = exec.Factory
			next.Parallelism = 1

			var err error
			switch tt.operation {
			case "refresh":
				_, err = next.Refresh(t.Context())
			case "destroy":
				next.Destroy = true
				_, err = planAndApply(next)
			default:
				_, err = planAndApply(next)
			}
			require.NoError(t, err)
			require.NotEmpty(t, reads)
			for _, ep := range reads {
				assert.Equal(t, "region-a", ep)
			}
			if tt.operation == "destroy" || tt.operation == "orphan" {
				wantDeletes := []string{"region-a"}
				if tt.forEach {
					wantDeletes = []string{"region-a", "region-a"}
				}
				assert.Equal(t, wantDeletes, deletes)
			}
			if tt.operation == "refresh" && !tt.nested && !tt.forEach {
				after, err := exec.Store.Current(t.Context())
				require.NoError(t, err)
				sc := after.FindScope("resource.app")
				require.NotNil(t, sc)
				saved, err := sc.Arguments.PublicMap()
				require.NoError(t, err)
				assert.Equal(t, "region-a", saved["endpoint"])
				assert.Equal(t, "saved-note", saved["note"])
			}
		})
	}
}

func TestStateScopeKeepsSavedDefaultAndFillsNewDefault(t *testing.T) {
	var reads, deletes []string
	initialComp := syntaxResourceComposite(
		t, "app", scopeDefaultsFixture(t, "composite-default"),
	)
	initialComp.Libraries = configuredLibrariesRecording(&reads, &deletes)
	initialWrapper := &Library{}
	initialWrapper.AddComposite(initialComp)

	factory := scopeDefaultsFixture(t, "factory-omitted")
	first := scopedConfigurationExecutor(
		t, factory, map[string]*Library{"wrapper": initialWrapper},
	)
	applyOnce(t, first)
	reads = nil

	updatedComp := syntaxResourceComposite(
		t, "app", scopeDefaultsFixture(t, "composite-updated-default"),
	)
	updatedComp.Libraries = configuredLibrariesRecording(&reads, &deletes)
	updatedWrapper := &Library{}
	updatedWrapper.AddComposite(updatedComp)

	next := configurationTestExecutor(
		t, factory, map[string]*Library{"wrapper": updatedWrapper},
	)
	next.Store = first.Store
	next.Factory = first.Factory
	_, err := next.Refresh(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"region-a:added-default"}, reads)
}

func TestStateScopePreservesExplicitNullAndRemovedTemporaryInput(t *testing.T) {
	t.Run("explicit null is not replaced by default", func(t *testing.T) {
		var reads, deletes []string
		comp := syntaxResourceComposite(
			t, "app", scopeDefaultsFixture(t, "composite-nullable"),
		)
		comp.Libraries = configuredLibrariesRecording(&reads, &deletes)
		wrapper := &Library{}
		wrapper.AddComposite(comp)
		libs := map[string]*Library{"wrapper": wrapper}

		first := scopedConfigurationExecutor(
			t, scopeDefaultsFixture(t, "factory-explicit-null"), libs,
		)
		applyOnce(t, first)
		reads = nil

		next := configurationTestExecutor(
			t, scopeDefaultsFixture(t, "factory-omitted"), libs,
		)
		next.Store = first.Store
		next.Factory = first.Factory
		_, err := next.Refresh(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{"null-endpoint"}, reads)
	})

	t.Run("removed temporary input stays an error", func(t *testing.T) {
		var reads, deletes []string
		comp := syntaxResourceComposite(
			t, "app", scopeDefaultsFixture(t, "composite-default"),
		)
		comp.Libraries = configuredLibrariesRecording(&reads, &deletes)
		wrapper := &Library{}
		wrapper.AddComposite(comp)
		libs := map[string]*Library{"wrapper": wrapper}

		first := scopedConfigurationExecutor(
			t, scopeDefaultsFixture(t, "factory-omitted"), libs,
		)
		applyOnce(t, first)
		snap, err := first.Store.Current(t.Context())
		require.NoError(t, err)
		sc := snap.FindScope("resource.app")
		require.NotNil(t, sc)
		sc.Arguments = &state.Projection{
			Kind: state.ProjectionObject,
			Members: map[string]state.Projection{
				"endpoint": {Kind: state.ProjectionTemporary},
			},
		}
		rev, err := first.Store.Write(t.Context(), snap)
		require.NoError(t, err)
		require.NoError(t, first.Store.SetCurrent(t.Context(), rev))
		reads = nil

		next := configurationTestExecutor(
			t, scopeDefaultsFixture(t, "factory-omitted"), libs,
		)
		next.Store = first.Store
		next.Factory = first.Factory
		_, err = next.Refresh(t.Context())
		require.Error(t, err)
		assert.Empty(t, reads)
		assert.Empty(t, slices.Clone(deletes))
	})
}
