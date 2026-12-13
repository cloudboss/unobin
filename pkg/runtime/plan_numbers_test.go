package runtime

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestSavedPlanPreservesNumericKinds(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/numeric-fidelity", "division")
	tests := []struct {
		name  string
		input any
		half  any
	}{
		{name: "integer", input: int64(3), half: int64(1)},
		{name: "fraction", input: 3.5, half: 1.75},
		{name: "integral float", input: 3.0, half: 1.5},
		{name: "zero float", input: 0.0, half: 0.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := state.FactoryInfo{Name: "test"}
			exec := planTestExecutor(t, src, testModules(), newStateStore(t), info)
			exec.Inputs = map[string]any{"amount": tt.input}
			plan, err := exec.Plan(t.Context())
			require.NoError(t, err)
			require.Equal(t, tt.input, plan.Inputs["amount"])

			exec.Inputs = nil
			res, err := planAndApplyExisting(exec, plan)
			require.NoError(t, err)
			assert.Equal(t, tt.half, res.Outputs["half"])
		})
	}
}

func TestSavedPlanKeepsLargeFloatObservationAndBackendBody(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/observations", "lookup")
	large := math.Nextafter(1e18, math.Inf(1))
	d := &observedLookup{result: map[string]any{"id": large}}
	libs := testModules()
	libs["core"].DataSources["dial"] = MakeDataSourceWith[observedLookup, any, any](
		func() *observedLookup { return d },
	)
	exec := planTestExecutor(t, src, libs, newStateStore(t), state.FactoryInfo{Name: "test"})
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	plan.Backend = &StateRef{
		Name: "local",
		Body: map[string]any{"retries": float64(3), "limit": int64(3)},
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	decoded, err := DecodePlan(encoded)
	require.NoError(t, err)
	assert.Equal(t, float64(3), decoded.Backend.Body["retries"])
	assert.Equal(t, int64(3), decoded.Backend.Body["limit"])

	_, err = exec.ApplyPlan(t.Context(), decoded)
	require.NoError(t, err)
}

func TestShortValueDistinguishesIntAndFloat(t *testing.T) {
	assert.Equal(t, "3", shortValue(int64(3)))
	assert.Equal(t, "3.0", shortValue(float64(3)))
	assert.NotEqual(t, shortValue(int64(3)), shortValue(float64(3)))
}
