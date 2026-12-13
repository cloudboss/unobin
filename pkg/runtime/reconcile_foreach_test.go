package runtime

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func reconcileForEachFixture(t *testing.T, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/reconcile-foreach", name)
}

func TestReconcileUpdatesForEachCompositeValues(t *testing.T) {
	var bCreated atomic.Bool
	c := &resourceCounters{}
	c.readFn = func(prior any) (any, error) {
		out := prior.(map[string]any)
		if out["name"] == "a" && bCreated.Load() {
			out["size"] = int64(99)
		}
		return out, nil
	}
	libs := resourceModules(c)
	pass := syntaxResourceComposite(t, "pass", reconcileForEachFixture(t, "pass"))
	libs["nested"] = &Library{
		Name: "nested",
		ResourceComposites: map[string]*CompositeType{
			"pass": pass,
		},
	}

	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}
	first := planTestExecutor(t, reconcileForEachFixture(t, "step1-base"), libs, store, info)
	applyOnce(t, first)

	second := planTestExecutor(t, reconcileForEachFixture(t, "step2-each"), libs, store, info)
	plan, err := second.Plan(t.Context())
	require.NoError(t, err)
	bCreated.Store(true)
	res, err := planAndApplyExisting(second, plan)
	require.NoError(t, err)

	assert.EqualValues(t, 99, res.Outputs["size"])
	assert.EqualValues(t, 99, res.Outputs["direct"])
	assert.EqualValues(t, 100, res.Outputs["repeated-one"])
	assert.EqualValues(t, 199, res.Outputs["repeated-two"])

	snap, err := store.Current(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 100, snap.Outputs["repeated-one"])
	assert.EqualValues(t, 199, snap.Outputs["repeated-two"])
	assert.EqualValues(t, 100, findEntry(t, snap, "resource.repeated['one']").Outputs["size"])
	assert.EqualValues(t, 199, findEntry(t, snap, "resource.repeated['two']").Outputs["size"])
}

func TestReconcileUpdatesNestedCompositeReadingParentLocal(t *testing.T) {
	c := &resourceCounters{
		readFn: func(prior any) (any, error) {
			out := prior.(map[string]any)
			if out["name"] == "a" {
				out["size"] = int64(50)
			}
			if out["name"] == "inner-a" {
				out["size"] = int64(70)
			}
			return out, nil
		},
	}
	libs := resourceModules(c)
	pass := syntaxResourceComposite(t, "pass", reconcileForEachFixture(t, "pass"))
	nestedLib := &Library{
		Name: "nested",
		ResourceComposites: map[string]*CompositeType{
			"pass": pass,
		},
	}
	outer := syntaxResourceComposite(t, "outer", reconcileForEachFixture(t, "parent-local"))
	outer.Libraries = map[string]*Library{
		"core":   libs["core"],
		"nested": nestedLib,
	}
	nestedLib.ResourceComposites["outer"] = outer
	libs["nested"] = nestedLib

	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}
	exec := planTestExecutor(
		t, reconcileForEachFixture(t, "nested-local-factory"), libs, store, info,
	)
	res := applyOnce(t, exec)
	assert.EqualValues(t, 60, res.Outputs["from-input"])
	assert.EqualValues(t, 75, res.Outputs["from-inner"])
}

func TestReconcileKeepsFixedKeysWhenIterableChangesKeys(t *testing.T) {
	var mutateA atomic.Bool
	c := &resourceCounters{
		readFn: func(prior any) (any, error) {
			out := prior.(map[string]any)
			if out["name"] == "a" && mutateA.Load() {
				out["size"] = int64(99)
			}
			return out, nil
		},
	}
	libs := resourceModules(c)
	pass := syntaxResourceComposite(t, "pass", reconcileForEachFixture(t, "pass"))
	libs["nested"] = &Library{
		Name: "nested",
		ResourceComposites: map[string]*CompositeType{
			"pass": pass,
		},
	}

	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}
	applyOnce(t, planTestExecutor(t, reconcileForEachFixture(t, "step1-base"), libs, store, info))

	second := planTestExecutor(
		t, reconcileForEachFixture(t, "step2-keys-change"), libs, store, info,
	)
	plan, err := second.Plan(t.Context())
	require.NoError(t, err)
	mutateA.Store(true)
	res, err := planAndApplyExisting(second, plan)
	require.NoError(t, err)
	assert.EqualValues(t, 99, res.Outputs["size"])
	assert.EqualValues(t, 1, res.Outputs["repeated"])
}
