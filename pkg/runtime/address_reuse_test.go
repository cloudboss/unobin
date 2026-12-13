package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func addressReuseFixture(t *testing.T, name string) string {
	t.Helper()
	return ubtest.ReadValidFixture(t, "testdata/ub/address-reuse", name)
}

func addressReuseLibs(t *testing.T, c *resourceCounters) map[string]*Library {
	t.Helper()
	libs := resourceModules(c)
	libs["nested"] = &Library{
		Name: "nested",
		ResourceComposites: map[string]*CompositeType{
			"pass": syntaxResourceComposite(t, "pass", addressReuseFixture(t, "pass")),
		},
	}
	return libs
}

func TestPlanRejectsPrimitiveToCompositeAddressReuse(t *testing.T) {
	var c resourceCounters
	libs := addressReuseLibs(t, &c)
	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}

	applyOnce(t, planTestExecutor(t, addressReuseFixture(t, "primitive-one"), libs, store, info))

	after := planTestExecutor(t, addressReuseFixture(t, "composite-one"), libs, store, info)
	_, err := after.Plan(t.Context())
	require.Error(t, err)
	assert.ErrorContains(t, err, "resource.one")
	assert.ErrorContains(t, err, "state-moves")
	assert.Zero(t, c.deletes)
}

func TestPlanRejectsCompositeToPrimitiveAddressReuse(t *testing.T) {
	t.Run("different binding", func(t *testing.T) {
		var c resourceCounters
		libs := addressReuseLibs(t, &c)
		store := newStateStore(t)
		info := state.FactoryInfo{Name: "test"}

		applyOnce(t, planTestExecutor(t, addressReuseFixture(t, "composite-one"), libs, store, info))

		after := planTestExecutor(t, addressReuseFixture(t, "primitive-one"), libs, store, info)
		_, err := after.Plan(t.Context())
		require.Error(t, err)
		assert.ErrorContains(t, err, "resource.one")
		assert.ErrorContains(t, err, "state-moves")
		assert.Zero(t, c.reads)
	})

	t.Run("same binding", func(t *testing.T) {
		var c resourceCounters
		beforeLibs := map[string]*Library{
			"core": {
				Name: "core",
				ResourceComposites: map[string]*CompositeType{
					"thing": syntaxResourceComposite(t, "thing", addressReuseFixture(t, "pass")),
				},
			},
		}
		store := newStateStore(t)
		info := state.FactoryInfo{Name: "test"}
		applyOnce(t, planTestExecutor(
			t, addressReuseFixture(t, "composite-same-binding"), beforeLibs, store, info,
		))

		afterLibs := resourceModules(&c)
		after := planTestExecutor(t, addressReuseFixture(t, "primitive-one"), afterLibs, store, info)
		_, err := after.Plan(t.Context())
		require.Error(t, err)
		assert.ErrorContains(t, err, "resource.one")
		assert.ErrorContains(t, err, "state-moves")
		assert.Zero(t, c.reads)
	})
}

func TestPlanRejectsForEachPrimitiveToCompositeAddressReuse(t *testing.T) {
	var c resourceCounters
	libs := addressReuseLibs(t, &c)
	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}

	applyOnce(
		t, planTestExecutor(t, addressReuseFixture(t, "foreach-primitive"), libs, store, info),
	)

	after := planTestExecutor(t, addressReuseFixture(t, "foreach-composite"), libs, store, info)
	_, err := after.Plan(t.Context())
	require.Error(t, err)
	assert.ErrorContains(t, err, "resource.one['a']")
	assert.ErrorContains(t, err, "state-moves")
	assert.Zero(t, c.deletes)
}

func TestPlanRejectsNestedForEachInternalAddressReuse(t *testing.T) {
	var c resourceCounters
	beforeLibs := addressReuseLibs(t, &c)
	outerBefore := syntaxResourceComposite(
		t, "outer", addressReuseFixture(t, "outer-primitive-child"),
	)
	outerBefore.Libraries = map[string]*Library{"core": beforeLibs["core"]}
	beforeLibs["nested"].ResourceComposites["outer"] = outerBefore

	store := newStateStore(t)
	info := state.FactoryInfo{Name: "test"}
	applyOnce(t, planTestExecutor(t, addressReuseFixture(t, "foreach-outer"), beforeLibs, store, info))

	afterLibs := addressReuseLibs(t, &c)
	outerAfter := syntaxResourceComposite(
		t, "outer", addressReuseFixture(t, "outer-composite-child"),
	)
	outerAfter.Libraries = map[string]*Library{"nested": afterLibs["nested"]}
	afterLibs["nested"].ResourceComposites["outer"] = outerAfter

	after := planTestExecutor(t, addressReuseFixture(t, "foreach-outer"), afterLibs, store, info)
	_, err := after.Plan(t.Context())
	require.Error(t, err)
	assert.ErrorContains(t, err, "resource.outer['a']/resource.inner")
	assert.ErrorContains(t, err, "state-moves")
}

func TestPlanAllowsAddressReuseAfterStateMoves(t *testing.T) {
	t.Run("primitive moved before composite reuse", func(t *testing.T) {
		var c resourceCounters
		libs := addressReuseLibs(t, &c)
		store := newStateStore(t)
		info := state.FactoryInfo{Name: "test"}

		applyOnce(t, planTestExecutor(t, addressReuseFixture(t, "primitive-one"), libs, store, info))

		after := planTestExecutor(
			t, addressReuseFixture(t, "state-move-primitive-to-composite"), libs, store, info,
		)
		plan, err := after.Plan(t.Context())
		require.NoError(t, err)
		_, err = planAndApplyExisting(after, plan)
		require.NoError(t, err)
		assert.Zero(t, c.deletes)
	})

	t.Run("composite moved before primitive reuse", func(t *testing.T) {
		var c resourceCounters
		libs := addressReuseLibs(t, &c)
		store := newStateStore(t)
		info := state.FactoryInfo{Name: "test"}

		applyOnce(t, planTestExecutor(t, addressReuseFixture(t, "composite-one"), libs, store, info))

		after := planTestExecutor(
			t, addressReuseFixture(t, "state-move-composite-to-primitive"), libs, store, info,
		)
		plan, err := after.Plan(t.Context())
		require.NoError(t, err)
		_, err = planAndApplyExisting(after, plan)
		require.NoError(t, err)
		assert.EqualValues(t, 1, c.creates)
	})
}
