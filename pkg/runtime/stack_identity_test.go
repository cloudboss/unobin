package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type stackIdentityBackend struct {
	state.Backend
	lockCalls int
}

func (s *stackIdentityBackend) Lock(ctx context.Context) (state.Lock, error) {
	s.lockCalls++
	return s.Backend.Lock(ctx)
}

func TestApplyPlanStackIdentity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stack string
		valid bool
	}{
		{name: "matching stack", stack: "prod", valid: true},
		{name: "different stack", stack: "other"},
		{name: "missing stack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &stackIdentityBackend{Backend: newStateStore(t)}
			executor, plan := emptyApplyExecutor(t, store)
			plan.Stack = tc.stack
			result, err := executor.ApplyPlan(t.Context(), plan)
			if tc.valid {
				require.NoError(t, err)
				assert.Equal(t, 1, store.lockCalls)
				require.NotNil(t, result)
				snapshot, err := store.Current(t.Context())
				require.NoError(t, err)
				assert.Equal(t, "prod", snapshot.Stack)
				return
			}
			require.ErrorContains(t, err, "stack")
			assert.Zero(t, store.lockCalls)
			assert.Nil(t, result)
			failure, ok := AsApplyFailure(err)
			require.True(t, ok)
			assert.Equal(t, ApplyFailureSetup, failure.Stage)
			_, err = store.CurrentRev(t.Context())
			assert.ErrorIs(t, err, state.ErrNoCurrent)
		})
	}
}

func TestCurrentStateBeforeProviderCalls(t *testing.T) {
	var got strings.Builder
	for _, problem := range []string{"blank", "foreign", "unnamed"} {
		var calls resourceCounters
		store := newStateStore(t)
		factory := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, refreshFixture(t, "resource-one"),
			resourceModules(&calls), store, factory)
		applyOnce(t, exec)
		exec.Factory.Version = "v1"
		exec.Factory.ContentRevision = "c1"
		exec.Destroy = true
		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)
		if problem == "blank" {
			dir := filepath.Join(store.Root, store.Factory, store.Stack())
			require.NoError(t, os.WriteFile(filepath.Join(dir, "current"), nil, 0o600))
		} else {
			snap, err := store.Current(t.Context())
			require.NoError(t, err)
			snap.Stack = ""
			if problem == "foreign" {
				snap.Stack = "staging"
			}
			rev, err := store.Write(t.Context(), snap)
			require.NoError(t, err)
			require.NoError(t, store.SetCurrent(t.Context(), rev))
			plan.StateRev = rev
		}
		calls = resourceCounters{}
		_, planErr := exec.Plan(t.Context())
		_, applyErr := planAndApplyExisting(exec, plan)
		_, refreshErr := exec.Refresh(t.Context())
		exec.Destroy = false
		_, updateErr := planAndApply(exec)
		for _, op := range []struct {
			name string
			err  error
		}{
			{"destroy plan", planErr}, {"destroy apply", applyErr},
			{"refresh", refreshErr}, {"update", updateErr},
		} {
			fmt.Fprintln(&got, problem, op.name, strings.ReplaceAll(
				runtimeErrorString(op.err), plan.StateRev, "<revision>",
			))
		}
		fmt.Fprintln(&got, "creates, reads, updates, deletes",
			calls.creates, calls.reads, calls.updates, calls.deletes)
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/current-state.txt"), got.String())
}
