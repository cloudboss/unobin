package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type triggerTestAction struct {
	ActionRegistration
	runs int
}

func (a *triggerTestAction) Run(ctx context.Context, receiver, cfg any) (any, error) {
	a.runs++
	return a.ActionRegistration.Run(ctx, receiver, cfg)
}

func TestActionTriggerEvaluatesBeforeRun(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		wantErr string
	}{
		{
			name:    "deferred evaluation error stops before run",
			fixture: "deferred-error",
			wantErr: "division by zero",
		},
		{
			name:    "apply-time unresolved trigger stops before run",
			fixture: "missing-field",
			wantErr: "not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := ubtest.ReadValidFixture(t, "testdata/ub/trigger-apply", tt.fixture)
			libs := resourceModules(new(resourceCounters))
			action := &triggerTestAction{ActionRegistration: testModules()["core"].Actions["echo"]}
			libs["core"].Actions = map[string]ActionRegistration{"echo": action}
			store := newStateStore(t)
			exec := planTestExecutor(t, src, libs, store, state.FactoryInfo{Name: "test"})

			plan, err := exec.Plan(t.Context())
			require.NoError(t, err)
			step := findStep(t, plan, "action.hi")
			require.Empty(t, step.TriggerHash)

			_, err = planAndApplyExisting(exec, plan)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Zero(t, action.runs)

			snap, err := store.Current(t.Context())
			require.NoError(t, err)
			require.NotNil(t, snap.Find("resource.a"))
			assert.Equal(t, "fake-a", snap.Find("resource.a").Outputs["id"])
			assert.Nil(t, snap.Find("action.hi"))
		})
	}
}

func TestActionTriggerAlwaysStoresEmptyHash(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/trigger-apply", "always")
	libs := resourceModules(new(resourceCounters))
	action := &triggerTestAction{ActionRegistration: testModules()["core"].Actions["echo"]}
	libs["core"].Actions = map[string]ActionRegistration{"echo": action}
	store := newStateStore(t)
	exec := planTestExecutor(t, src, libs, store, state.FactoryInfo{Name: "test"})

	applyOnce(t, exec)
	assert.Equal(t, 1, action.runs)
	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	ent := snap.Find("action.hi")
	require.NotNil(t, ent)
	assert.Empty(t, ent.TriggerHash)

	applyOnce(t, exec)
	assert.Equal(t, 2, action.runs)
}

func TestActionTriggerSkipStillValidatesTrigger(t *testing.T) {
	src := ubtest.ReadValidFixture(t, "testdata/ub/trigger-apply", "deferred-error")
	libs := resourceModules(new(resourceCounters))
	action := &triggerTestAction{ActionRegistration: testModules()["core"].Actions["echo"]}
	libs["core"].Actions = map[string]ActionRegistration{"echo": action}
	store := newStateStore(t)
	exec := planTestExecutor(t, src, libs, store, state.FactoryInfo{Name: "test"})

	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	step := findStep(t, plan, "action.hi")
	step.Decision = DecisionSkip
	step.TriggerHash = "prior-hash"

	_, err = planAndApplyExisting(exec, plan)
	require.ErrorContains(t, err, "division by zero")
	assert.Zero(t, action.runs)
}
