package runtime

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestReconcileUpdatesRetainedDependencyAfterConsumerRemoval(t *testing.T) {
	var c resourceCounters
	store := newStateStore(t)
	libs := resourceModules(&c)
	info := state.FactoryInfo{Name: "test-stack"}
	makeExec := func(name string) *Executor {
		src := ubtest.ReadValidFixture(t, "testdata/ub/reconcile-removal", name)
		return planTestExecutor(t, src, libs, store, info)
	}
	c.readFn = func(prior any) (any, error) {
		m := prior.(map[string]any)
		if m["name"] == "a" && atomic.LoadInt64(&c.deletes) > 0 {
			m["size"] = int64(99)
		}
		return m, nil
	}

	first := applyOnce(t, makeExec("initial"))
	require.EqualValues(t, 1, first.Outputs["a-size"])

	result := applyOnce(t, makeExec("retained"))
	require.EqualValues(t, 1, c.deletes)
	after, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, after.Find("resource.b"))
	assert.EqualValues(t, 99, result.Outputs["a-size"])
	assert.EqualValues(t, 99, after.Outputs["a-size"])
	assert.EqualValues(t, 99, after.Find("resource.a").Outputs["size"])

	// Complete stack destruction skips reconciliation reads.
	destroyExec := makeExec("retained")
	destroyExec.Destroy = true
	plan, err := destroyExec.Plan(t.Context())
	require.NoError(t, err)
	readsAfterPlan := atomic.LoadInt64(&c.reads)
	_, err = planAndApplyExisting(destroyExec, plan)
	require.NoError(t, err)
	// Only the pre-delete read runs during destroy; no post-apply reconciliation read.
	assert.Equal(t, readsAfterPlan+1, atomic.LoadInt64(&c.reads))
}

func TestReconcileUpdatesPriorDependencyWhenConsumerRepoints(t *testing.T) {
	var c resourceCounters
	store := newStateStore(t)
	libs := resourceModules(&c)
	info := state.FactoryInfo{Name: "test-stack"}
	makeExec := func(name string) *Executor {
		src := ubtest.ReadValidFixture(t, "testdata/ub/reconcile-removal", name)
		return planTestExecutor(t, src, libs, store, info)
	}
	c.readFn = func(prior any) (any, error) {
		m := prior.(map[string]any)
		if m["name"] == "a" && atomic.LoadInt64(&c.updates) > 0 {
			m["size"] = int64(77)
		}
		if m["name"] == "c" && atomic.LoadInt64(&c.updates) > 0 {
			m["size"] = int64(88)
		}
		return m, nil
	}

	applyOnce(t, makeExec("initial"))
	result := applyOnce(t, makeExec("repointed"))
	require.EqualValues(t, 1, c.updates)
	after, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 77, result.Outputs["a-size"])
	assert.EqualValues(t, 77, after.Find("resource.a").Outputs["size"])
	assert.EqualValues(t, 88, result.Outputs["c-size"])
	assert.EqualValues(t, 88, after.Find("resource.c").Outputs["size"])
}
