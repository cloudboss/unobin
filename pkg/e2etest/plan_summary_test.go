package e2etest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestFullPlanComparisonDetectsChangesOutsideStepInputs(t *testing.T) {
	for _, field := range []string{"configuration", "prior-configuration", "prior-outputs",
		"observed-outputs", "root-inputs", "backend", "state-moves"} {
		t.Run(field, func(t *testing.T) {
			dir := t.TempDir()
			plan := &runtime.Plan{
				Factory: state.FactoryInfo{ContentRevision: "abcdef123456"},
				Steps: []*runtime.PlanStep{{Address: "resource.item",
					Inputs: map[string]any{"name": "same"}}},
			}
			write := func() {
				body, err := runtime.SealPlan(t.Context(), plan, encrypters.Noop{})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.ubp"), body, 0o600))
			}
			write()
			checks := []PlanSummaryCheck{{Path: "plan.ubp", Want: "plan.json", Full: true}}
			require.NoError(t, comparePlanSummaries(dir, dir, checks, true))
			summary, err := planSummaryJSON(dir, "plan.ubp", true, false)
			require.NoError(t, err)
			value := map[string]any{"token": "must-remain-visible"}
			proj, err := state.ProjectPublicMap(value)
			require.NoError(t, err)
			switch field {
			case "configuration":
				plan.Steps[0].Configuration = proj
			case "prior-configuration":
				plan.Steps[0].PriorConfiguration = proj
			case "prior-outputs":
				plan.Steps[0].PriorOutputs = value
			case "observed-outputs":
				plan.Steps[0].ObservedOutputs = value
			case "root-inputs":
				plan.Inputs = value
			case "backend":
				plan.Backend = &runtime.StateRef{Name: "local", Body: value}
			case "state-moves":
				plan.StateMoves = []runtime.PlannedEntryMove{{}}
			}
			write()
			unchanged, err := planSummaryJSON(dir, "plan.ubp", true, false)
			require.NoError(t, err)
			assert.Equal(t, summary, unchanged)
			err = comparePlanSummaries(dir, dir, checks, false)
			require.ErrorContains(t, err, "differs from golden")
		})
	}
}

func TestFullPlanNormalizesOnlyMetadata(t *testing.T) {
	plan := &runtime.PlanFile{
		Factory:  runtime.FactoryRef{ContentRevision: "abcdef123456"},
		StateRev: "old", GeneratedAt: time.Now().UTC(),
		Inputs: map[string]any{"token": "abcdef123456", "generated-at": "secret"},
	}
	first, err := fullPlanJSON(plan)
	require.NoError(t, err)
	plan.Factory.ContentRevision = "123456abcdef"
	plan.StateRev = "new"
	plan.GeneratedAt = plan.GeneratedAt.Add(time.Hour)
	second, err := fullPlanJSON(plan)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Contains(t, first, `"token": "abcdef123456"`)
	assert.Contains(t, first, `"generated-at": "secret"`)
}
