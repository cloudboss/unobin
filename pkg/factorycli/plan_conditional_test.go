package factorycli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestSavedPlanMasksPriorAndCurrentValues(t *testing.T) {
	step := &runtime.PlanStep{
		Address: "resource.node['one']", Kind: runtime.NodeResource,
		Decision: runtime.DecisionUpdate,
		PriorInputs: map[string]any{
			"changed": "first", "hidden": "public", "kept": "same", "removed": "dropped",
		},
		Inputs:                map[string]any{"changed": "fixed", "hidden": "next", "kept": "same"},
		PriorSensitiveInputs:  []string{"changed", "kept", "removed"},
		SensitiveInputs:       []string{"hidden"},
		PriorOutputs:          map[string]any{"old": "before", "new": "public"},
		ObservedOutputs:       map[string]any{"old": "fixed", "new": "after"},
		PriorSensitiveOutputs: []string{"old"},
		SensitiveOutputs:      []string{"new"},
	}
	public := &runtime.PlanStep{
		Address: "resource.public", Kind: runtime.NodeResource, Decision: runtime.DecisionUpdate,
		PriorInputs:          map[string]any{"token": "visible"},
		Inputs:               map[string]any{"token": "private"},
		PriorSensitiveInputs: []string{},
		SensitiveInputs:      []string{"token"},
	}
	plan := &runtime.Plan{Stack: "dev", Steps: []*runtime.PlanStep{step, public}}
	encoded, err := runtime.EncodePlan(plan)
	require.NoError(t, err)
	saved, err := runtime.DecodePlan(encoded)
	require.NoError(t, err)
	require.Equal(t, []runtime.PlanStep{*step, *public}, saved.Steps)
	var got bytes.Buffer
	plan.Steps = []*runtime.PlanStep{&saved.Steps[0], &saved.Steps[1]}
	printPlan(&got, plan, true)
	require.Equal(t, ubtest.ReadFixture(t, "testdata/saved-sensitivity.txt"), got.String())
}

func TestPlanRendersConditionalReplacement(t *testing.T) {
	step := &runtime.PlanStep{
		Address: "resource.instance", Kind: runtime.NodeResource,
		Decision:                  runtime.DecisionReplace,
		AllowedDecisions:          []runtime.Decision{runtime.DecisionUpdate, runtime.DecisionReplace},
		Inputs:                    map[string]any{"subnet": nil},
		UnresolvedInputs:          map[string][]string{"subnet": {"resource.subnet.id"}},
		PendingReplacementReasons: []string{"subnet"},
	}
	plan := &runtime.Plan{Steps: []*runtime.PlanStep{step}}
	var out bytes.Buffer
	printPlan(&out, plan, true)
	require.Contains(t, out.String(), "[?] resource.instance  (update or replace)")
	require.Contains(t, out.String(), "replacement depends on resolved value")
	require.Contains(t, out.String(), "0 to replace")
	require.Contains(t, out.String(), "1 conditional")
	require.NotContains(t, out.String(), "forces replacement")

	summary, err := buildPlanSummary(Info{}, plan, nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, 1, summary.Summary.Conditional)
	require.Zero(t, summary.Summary.Replace)
	require.Equal(t, step.AllowedDecisions, summary.Steps[0].AllowedDecisions)
	require.Equal(t, []string{"subnet"}, summary.Steps[0].PendingReplacementReasons)
	require.Empty(t, summary.Steps[0].ReplacementReasons)
}

func TestPlanRendersRemovedPriorInputs(t *testing.T) {
	step := &runtime.PlanStep{
		Address:         "resource.item",
		Kind:            runtime.NodeResource,
		Decision:        runtime.DecisionUpdate,
		Inputs:          map[string]any{"keep": "same"},
		PriorInputs:     map[string]any{"keep": "same", "dropped": "old", "secret": "s3cr3t"},
		SensitiveInputs: []string{"secret"},
	}
	var out bytes.Buffer
	printPlan(&out, &runtime.Plan{Steps: []*runtime.PlanStep{step}}, true)
	require.Contains(t, out.String(), "dropped: 'old' -> null")
	require.Contains(t, out.String(), "secret: <sensitive> -> <sensitive>")
	require.NotContains(t, out.String(), "s3cr3t")
}

func TestPlanRendersConditionalDecisionInGroupAndComposite(t *testing.T) {
	plan := &runtime.Plan{
		Steps: []*runtime.PlanStep{
			{
				Address:   "resource.comp",
				Kind:      runtime.NodeResource,
				Composite: true,
				Decision:  runtime.DecisionNoOp,
			},
			{
				Address:          "resource.comp/resource.child['a']",
				Kind:             runtime.NodeResource,
				Decision:         runtime.DecisionNoOp,
				AllowedDecisions: []runtime.Decision{runtime.DecisionNoOp, runtime.DecisionReplace},
			},
		},
	}
	var out bytes.Buffer
	printPlan(&out, plan, true)
	require.Contains(t, out.String(), "(replace) resource.comp  (composite)")
	require.Contains(t, out.String(), "(replace) resource.child  (for-each, 1 instance)")
}
